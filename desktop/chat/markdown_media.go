package chat

import (
	"container/list"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"weak"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	DefaultImageLRUCapacity          = 64
	DefaultImageLRUBytes     int64   = 16 << 20
	maxOversizedImageEntries         = 2
	maxOversizedTotalBytes   int64   = 16 << 20
	markdownImageMaxHeightPX float32 = 384
)

var (
	sharedChatImageLRUOnce sync.Once
	sharedChatImageLRU     *ImageLRU
)

func SharedChatImageLRU() *ImageLRU {
	sharedChatImageLRUOnce.Do(func() {
		sharedChatImageLRU = NewImageLRU(nil, DefaultImageLRUCapacity)
	})
	return sharedChatImageLRU
}

type imageLRUEntry struct {
	url   string
	src   ui.ImageSource
	bytes int64
}

// ImageLRU bounds markdown.Options' internal sync.Map image cache via Options.SetImage(url, nil).
type ImageLRU struct {
	mu             sync.Mutex
	cap            int
	maxBytes       int64
	totalBytes     int64
	opts           []weak.Pointer[markdown.Options]
	order          *list.List
	entries        map[string]*list.Element
	oversized      *list.List
	oversizedByURL map[string]*list.Element
	oversizedBytes int64
	subs           map[string]map[int]func(ui.ImageSource)
	nextSub        int
	loading        map[string]bool
}

func NewImageLRU(opts *markdown.Options, capacity int) *ImageLRU {
	if capacity <= 0 {
		capacity = DefaultImageLRUCapacity
	}
	lru := &ImageLRU{
		cap:            capacity,
		maxBytes:       DefaultImageLRUBytes,
		order:          list.New(),
		entries:        make(map[string]*list.Element, capacity),
		oversized:      list.New(),
		oversizedByURL: make(map[string]*list.Element, maxOversizedImageEntries),
	}
	lru.bindOptionsLocked(opts)
	return lru
}

func (c *ImageLRU) bindOptionsLocked(opts *markdown.Options) {
	if opts == nil {
		return
	}
	kept := c.opts[:0]
	found := false
	for _, wp := range c.opts {
		v := wp.Value()
		if v == nil {
			continue
		}
		if v == opts {
			found = true
		}
		kept = append(kept, wp)
	}
	if !found {
		kept = append(kept, weak.Make(opts))
	}
	c.opts = kept
}

func (c *ImageLRU) liveOptionsLocked() []*markdown.Options {
	if len(c.opts) == 0 {
		return nil
	}
	kept := c.opts[:0]
	live := make([]*markdown.Options, 0, len(c.opts))
	for _, wp := range c.opts {
		v := wp.Value()
		if v == nil {
			continue
		}
		kept = append(kept, wp)
		live = append(live, v)
	}
	c.opts = kept
	return live
}

// SetMaxBytes sets the decoded RGBA byte ceiling (<= 0 disables the byte cap).
func (c *ImageLRU) SetMaxBytes(limit int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.maxBytes = limit
	var evicted []string
	for c.maxBytes > 0 && c.totalBytes > c.maxBytes {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*imageLRUEntry)
		c.order.Remove(back)
		delete(c.entries, ent.url)
		c.totalBytes -= ent.bytes
		evicted = append(evicted, ent.url)
	}
	liveOpts := c.liveOptionsLocked()
	c.mu.Unlock()
	for _, o := range liveOpts {
		for _, oldURL := range evicted {
			o.SetImage(oldURL, nil)
		}
	}
}

func imageSourceBytes(src ui.ImageSource) int64 {
	if src == nil {
		return 0
	}
	if sizer, ok := src.(interface{ Size() (int, int) }); ok {
		w, h := sizer.Size()
		if w > 0 && h > 0 {
			return int64(w) * int64(h) * 4
		}
	}
	return 256 << 10
}

func (c *ImageLRU) BindOptions(opts *markdown.Options) {
	if c == nil || opts == nil {
		return
	}
	c.mu.Lock()
	c.bindOptionsLocked(opts)
	c.mu.Unlock()
}

func releaseDecodedBitmapPixels(src ui.ImageSource) {
	if bmp, ok := src.(*ui.Bitmap); ok && bmp != nil {
		bmp.ReleasePixels()
	}
}

// WrapLoadImage tracks decoded URLs in the LRU and evicts old entries via Options.SetImage(url, nil).
func (c *ImageLRU) WrapLoadImage(
	loader func(url string) (ui.ImageSource, error),
) func(url string) (ui.ImageSource, error) {
	if loader == nil {
		return nil
	}
	return func(url string) (ui.ImageSource, error) {
		src, err := loader(url)
		if err != nil || src == nil {
			return src, err
		}
		releaseDecodedBitmapPixels(src)
		c.Put(url, src)
		return src, nil
	}
}

func (c *ImageLRU) Get(url string) ui.ImageSource {
	if c == nil || url == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[url]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*imageLRUEntry).src
	}
	if elem, ok := c.oversizedByURL[url]; ok {
		c.oversized.MoveToFront(elem)
		return elem.Value.(*imageLRUEntry).src
	}
	return nil
}

func (c *ImageLRU) subscribeOrGet(url string, fn func(ui.ImageSource)) (ui.ImageSource, func()) {
	if c == nil || url == "" {
		return nil, func() {}
	}
	c.mu.Lock()
	var existing ui.ImageSource
	if elem, ok := c.entries[url]; ok {
		c.order.MoveToFront(elem)
		existing = elem.Value.(*imageLRUEntry).src
	} else if elem, ok := c.oversizedByURL[url]; ok {
		c.oversized.MoveToFront(elem)
		existing = elem.Value.(*imageLRUEntry).src
	}
	var id int
	registered := false
	if fn != nil {
		if c.subs == nil {
			c.subs = make(map[string]map[int]func(ui.ImageSource))
		}
		byURL := c.subs[url]
		if byURL == nil {
			byURL = make(map[int]func(ui.ImageSource))
			c.subs[url] = byURL
		}
		id = c.nextSub
		c.nextSub++
		byURL[id] = fn
		registered = true
	}
	c.mu.Unlock()
	if !registered {
		return existing, func() {}
	}
	return existing, func() {
		c.mu.Lock()
		if m := c.subs[url]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(c.subs, url)
			}
		}
		c.mu.Unlock()
	}
}

func (c *ImageLRU) beginLoad(url string) bool {
	if c == nil || url == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loading == nil {
		c.loading = make(map[string]bool)
	}
	if c.loading[url] {
		return false
	}
	c.loading[url] = true
	return true
}

func (c *ImageLRU) endLoad(url string) {
	if c == nil || url == "" {
		return
	}
	c.mu.Lock()
	delete(c.loading, url)
	c.mu.Unlock()
}

// Put records url in the LRU, returning any evicted URLs cleared from markdown.Options.
func (c *ImageLRU) Put(url string, src ui.ImageSource) []string {
	if c == nil || url == "" || src == nil {
		return nil
	}
	c.mu.Lock()
	var evicted []string
	sz := imageSourceBytes(src)
	if c.maxBytes > 0 && sz > c.maxBytes {
		if elem, ok := c.entries[url]; ok {
			ent := elem.Value.(*imageLRUEntry)
			c.order.Remove(elem)
			delete(c.entries, ent.url)
			c.totalBytes -= ent.bytes
		}
		if c.oversized == nil {
			c.oversized = list.New()
			c.oversizedByURL = make(map[string]*list.Element, maxOversizedImageEntries)
		}
		if elem, ok := c.oversizedByURL[url]; ok {
			ent := elem.Value.(*imageLRUEntry)
			c.oversizedBytes -= ent.bytes
			ent.src = src
			ent.bytes = sz
			c.oversizedBytes += sz
			c.oversized.MoveToFront(elem)
		} else {
			elem := c.oversized.PushFront(&imageLRUEntry{url: url, src: src, bytes: sz})
			c.oversizedByURL[url] = elem
			c.oversizedBytes += sz
		}
		for c.oversized.Len() > maxOversizedImageEntries ||
			(c.oversized.Len() > 1 && c.oversizedBytes > maxOversizedTotalBytes) {
			back := c.oversized.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*imageLRUEntry)
			c.oversized.Remove(back)
			delete(c.oversizedByURL, ent.url)
			c.oversizedBytes -= ent.bytes
			evicted = append(evicted, ent.url)
		}
		liveOpts := c.liveOptionsLocked()
		var notify []func(ui.ImageSource)
		if m := c.subs[url]; len(m) > 0 {
			notify = make([]func(ui.ImageSource), 0, len(m))
			for _, fn := range m {
				notify = append(notify, fn)
			}
		}
		c.mu.Unlock()
		for _, o := range liveOpts {
			o.SetImage(url, src)
			for _, oldURL := range evicted {
				if oldURL != url {
					o.SetImage(oldURL, nil)
				}
			}
		}
		for _, fn := range notify {
			fn(src)
		}
		return evicted
	}
	if elem, ok := c.oversizedByURL[url]; ok {
		ent := elem.Value.(*imageLRUEntry)
		c.oversizedBytes -= ent.bytes
		c.oversized.Remove(elem)
		delete(c.oversizedByURL, url)
	}
	if elem, ok := c.entries[url]; ok {
		ent := elem.Value.(*imageLRUEntry)
		c.totalBytes -= ent.bytes
		ent.src = src
		ent.bytes = sz
		c.totalBytes += sz
		c.order.MoveToFront(elem)
	} else {
		elem := c.order.PushFront(&imageLRUEntry{url: url, src: src, bytes: sz})
		c.entries[url] = elem
		c.totalBytes += sz
	}
	for c.order.Len() > c.cap || (c.maxBytes > 0 && c.totalBytes > c.maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*imageLRUEntry)
		c.order.Remove(back)
		delete(c.entries, ent.url)
		c.totalBytes -= ent.bytes
		evicted = append(evicted, ent.url)
	}
	liveOpts := c.liveOptionsLocked()
	var notify []func(ui.ImageSource)
	if m := c.subs[url]; len(m) > 0 {
		notify = make([]func(ui.ImageSource), 0, len(m))
		for _, fn := range m {
			notify = append(notify, fn)
		}
	}
	c.mu.Unlock()

	for _, o := range liveOpts {
		o.SetImage(url, src)
		for _, oldURL := range evicted {
			o.SetImage(oldURL, nil)
		}
	}
	for _, fn := range notify {
		fn(src)
	}
	return evicted
}

func (c *ImageLRU) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len() + len(c.oversizedByURL)
}

// TrimIdle evicts oversized images and trims the LRU down to half its capacity and byte budget.
func (c *ImageLRU) TrimIdle() {
	if c == nil {
		return
	}
	c.mu.Lock()
	var evicted []string
	if c.oversized != nil {
		for c.oversized.Len() > 0 {
			back := c.oversized.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*imageLRUEntry)
			c.oversized.Remove(back)
			delete(c.oversizedByURL, ent.url)
			evicted = append(evicted, ent.url)
		}
		c.oversizedBytes = 0
	}
	targetCap := max(1, c.cap/2)
	targetBytes := c.maxBytes / 2
	for c.order.Len() > targetCap || (targetBytes > 0 && c.totalBytes > targetBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*imageLRUEntry)
		c.order.Remove(back)
		delete(c.entries, ent.url)
		c.totalBytes -= ent.bytes
		evicted = append(evicted, ent.url)
	}
	liveOpts := c.liveOptionsLocked()
	c.mu.Unlock()

	for _, o := range liveOpts {
		for _, oldURL := range evicted {
			o.SetImage(oldURL, nil)
		}
	}
}

func (c *ImageLRU) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	urls := make([]string, 0, len(c.entries)+len(c.oversizedByURL))
	for u := range c.entries {
		urls = append(urls, u)
	}
	for u := range c.oversizedByURL {
		urls = append(urls, u)
	}
	c.order.Init()
	clear(c.entries)
	if c.oversized != nil {
		c.oversized.Init()
	}
	clear(c.oversizedByURL)
	clear(c.loading)
	clear(c.subs)
	c.totalBytes = 0
	c.oversizedBytes = 0
	liveOpts := c.liveOptionsLocked()
	c.mu.Unlock()

	for _, o := range liveOpts {
		for _, u := range urls {
			o.SetImage(u, nil)
		}
		unregisterChatMarkdownMeta(o)
	}
}

type chatMarkdownMeta struct {
	scale     int
	baseLine  int
	state     weak.Pointer[SessionState]
	rowID     string
	cache     weak.Pointer[ImageLRU]
	loadImage func(url string) (ui.ImageSource, error)
}

type sessionImageLoaderEntry struct {
	cache     weak.Pointer[ImageLRU]
	loadImage func(url string) (ui.ImageSource, error)
}

var (
	chatMarkdownMetaMu   sync.RWMutex
	chatMarkdownMetas    = make(map[weak.Pointer[markdown.Options]]*chatMarkdownMeta)
	sessionImageLoaderMu sync.RWMutex
	sessionImageLoaders  = make(map[weak.Pointer[SessionState]]sessionImageLoaderEntry)
)

func cleanupSessionImageLoader(wp weak.Pointer[SessionState]) {
	sessionImageLoaderMu.Lock()
	delete(sessionImageLoaders, wp)
	sessionImageLoaderMu.Unlock()
}

func registerSessionImageLoader(state *SessionState, cache *ImageLRU, loadImage func(url string) (ui.ImageSource, error)) {
	if state == nil || (cache == nil && loadImage == nil) {
		return
	}
	wp := weak.Make(state)
	var cwp weak.Pointer[ImageLRU]
	if cache != nil {
		cwp = weak.Make(cache)
	}
	sessionImageLoaderMu.Lock()
	_, exists := sessionImageLoaders[wp]
	sessionImageLoaders[wp] = sessionImageLoaderEntry{cache: cwp, loadImage: loadImage}
	sessionImageLoaderMu.Unlock()
	if !exists {
		runtime.AddCleanup(state, cleanupSessionImageLoader, wp)
	}
}

func lookupSessionImageLoader(state *SessionState) (*ImageLRU, func(url string) (ui.ImageSource, error)) {
	if state == nil {
		return nil, nil
	}
	wp := weak.Make(state)
	sessionImageLoaderMu.RLock()
	ent := sessionImageLoaders[wp]
	sessionImageLoaderMu.RUnlock()
	return ent.cache.Value(), ent.loadImage
}

func cleanupChatMarkdownMeta(wp weak.Pointer[markdown.Options]) {
	chatMarkdownMetaMu.Lock()
	delete(chatMarkdownMetas, wp)
	chatMarkdownMetaMu.Unlock()
}

func updateChatMarkdownMeta(opts *markdown.Options, update func(*chatMarkdownMeta)) {
	if opts == nil {
		return
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	meta := chatMarkdownMetas[wp]
	created := meta == nil
	if created {
		meta = &chatMarkdownMeta{scale: DefaultFontScale, baseLine: 1}
		chatMarkdownMetas[wp] = meta
	}
	update(meta)
	chatMarkdownMetaMu.Unlock()
	if created {
		runtime.AddCleanup(opts, cleanupChatMarkdownMeta, wp)
	}
}

func bindMarkdownBaseLine(opts *markdown.Options, baseLine int) {
	if opts == nil {
		return
	}
	if baseLine < 1 {
		baseLine = 1
	}
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.baseLine = baseLine
	})
}

func lookupMarkdownBaseLine(opts *markdown.Options) int {
	if opts == nil {
		return 1
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil || meta.baseLine < 1 {
		return 1
	}
	return meta.baseLine
}

func registerChatMarkdownMeta(opts *markdown.Options, scale int) {
	clamped := ClampFontScale(scale)
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.scale = clamped
	})
}

func unregisterChatMarkdownMeta(opts *markdown.Options) {
	if opts == nil {
		return
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	delete(chatMarkdownMetas, wp)
	chatMarkdownMetaMu.Unlock()
}

func BindChatMarkdownLightbox(opts *markdown.Options, state *SessionState) {
	if opts == nil || state == nil {
		return
	}
	var cache *ImageLRU
	var loader func(url string) (ui.ImageSource, error)
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.state = weak.Make(state)
		cache = meta.cache.Value()
		loader = meta.loadImage
	})
	if cache != nil || loader != nil {
		registerSessionImageLoader(state, cache, loader)
	}
}

func bindMarkdownRowID(opts *markdown.Options, rowID string) {
	if opts == nil || rowID == "" {
		return
	}
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.rowID = rowID
	})
}

func lookupMarkdownRowID(opts *markdown.Options) string {
	if opts == nil {
		return ""
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return ""
	}
	return meta.rowID
}

func lookupMarkdownImageLoader(opts *markdown.Options) (*ImageLRU, func(url string) (ui.ImageSource, error)) {
	if opts == nil {
		return nil, nil
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return nil, nil
	}
	return meta.cache.Value(), meta.loadImage
}

func bindMarkdownImageLoader(opts *markdown.Options, cache *ImageLRU, loadImage func(url string) (ui.ImageSource, error)) {
	if opts == nil || (cache == nil && loadImage == nil) {
		return
	}
	var state *SessionState
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		if cache != nil {
			meta.cache = weak.Make(cache)
		} else {
			meta.cache = weak.Pointer[ImageLRU]{}
		}
		meta.loadImage = loadImage
		state = meta.state.Value()
	})
	if state != nil {
		registerSessionImageLoader(state, cache, loadImage)
	}
}

func lookupMarkdownLightboxState(opts *markdown.Options) *SessionState {
	if opts == nil {
		return nil
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta == nil {
		return nil
	}
	return meta.state.Value()
}

func currentMarkdownScale(opts *markdown.Options, fallback int) int {
	if opts == nil {
		return ClampFontScale(fallback)
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.RLock()
	meta := chatMarkdownMetas[wp]
	chatMarkdownMetaMu.RUnlock()
	if meta != nil && meta.scale > 0 {
		return ClampFontScale(meta.scale)
	}
	return ClampFontScale(fallback)
}

func updateMarkdownScale(t kit.Tokens, opts *markdown.Options, scale int) {
	clamped := ClampFontScale(scale)
	if opts == nil {
		return
	}
	wp := weak.Make(opts)
	chatMarkdownMetaMu.Lock()
	if meta := chatMarkdownMetas[wp]; meta != nil {
		meta.scale = clamped
	}
	chatMarkdownMetaMu.Unlock()
	if opts.Theme != nil {
		ct := resolveChatTokens(t, clamped)
		opts.Theme.FontSize = ct.BodySize
	}
}

func chatSVGViewLabels(t kit.Tokens) svgview.Labels {
	return svgview.Labels{
		Title:      t.T(i18n.KeyDeclarativeSvgTitle),
		Preview:    t.T(i18n.KeyDeclarativePreview),
		Source:     t.T(i18n.KeyDeclarativeSource),
		Copy:       t.T(i18n.KeyDeclarativeCopySource),
		Copied:     t.T(i18n.KeyCommonCopied),
		Lightbox:   t.T(i18n.KeyDeclarativeZoomLightbox),
		ResetZoom:  t.T(i18n.KeyPreviewResetZoomTo100),
		Streaming:  t.T(i18n.KeyDeclarativeSvgStreaming),
		ParseError: t.T(i18n.KeyDeclarativeSvgParseError),
		Warning:    t.T(i18n.KeyDeclarativeSvgUnsupported),
	}
}

func renderChatSVGFence(t kit.Tokens, opts *markdown.Options, b *markdown.CodeBlockView) {
	labels := chatSVGViewLabels(t)
	isOpen := ui.NewMemo(func() bool { return b.Open() })
	ui.Show(isOpen, func() {
		ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
		openui.RenderStreamingSVGCard(b, openui.StreamingSVGCardStyle{
			Tokens:      ct.Tokens,
			Labels:      labels,
			CardBG:      ct.CodeBG,
			SourceBG:    ct.CanvasBG,
			BorderColor: ct.HairlineSubtle,
			BorderWidth: ct.BorderWidth,
			Radius:      ChatRadiusMD,
			TitleStyle:  []s.Attr{ct.sansStyle(ct.UISize, s.Semibold), s.TextColor(ct.StrongInk), s.NoWrap(true)},
			CodeStyle:   []s.Attr{ct.monoStyle(ct.CodeSize), s.TextColor(ct.BodyInk)},
		})
	}, func() {
		ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
		svgview.View(svgview.Props{
			Tokens:    ct.Tokens,
			Source:    ui.Untrack(b.Code),
			Streaming: false,
			Labels:    labels,
			OnOpenLightbox: func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
				if st := lookupMarkdownLightboxState(opts); st != nil {
					st.OpenLightbox(&LightboxImage{
						Title:    title,
						Source:   doc,
						RawPNG:   rawPNG,
						NaturalW: w,
						NaturalH: h,
					})
				}
			},
		})
	})
}

type carouselSlide struct {
	text      string
	startLine int
}

func splitCarouselSlidesWithLines(src string) []carouselSlide {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	var slides []carouselSlide
	var cur strings.Builder
	curStartLine := 0
	flush := func() {
		if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
			slides = append(slides, carouselSlide{text: trimmed, startLine: curStartLine})
		}
		cur.Reset()
		curStartLine = 0
	}
	for idx, rawLine := range strings.Split(src, "\n") {
		lineNum := idx + 1
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.EqualFold(strings.TrimSpace(line), "<!-- slide -->") {
			flush()
			continue
		}
		if curStartLine == 0 && strings.TrimSpace(line) == "" {
			continue
		}
		if curStartLine == 0 {
			curStartLine = lineNum
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	flush()
	return slides
}

func renderChatCarouselFence(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	b *markdown.CodeBlockView,
) {
	activeIdx := ui.NewSignal(0)
	slidesMemo := ui.NewMemoFunc(func() []carouselSlide {
		return splitCarouselSlidesWithLines(b.Code())
	}, slices.Equal)
	scale := currentMarkdownScale(opts, DefaultFontScale)
	ct := resolveChatTokens(t, scale)

	step := func(delta int) {
		slides := slidesMemo.Peek()
		if len(slides) == 0 {
			return
		}
		next := activeIdx.Peek() + delta
		if next < 0 {
			next = 0
		}
		if next >= len(slides) {
			next = len(slides) - 1
		}
		activeIdx.Set(next)
	}

	parentBaseLine := lookupMarkdownBaseLine(opts)
	codeStartLine := parentBaseLine - 1 + b.SourceLine() + 1
	slideOpts := cloneMarkdownOptionsForSlice(t, opts, actions, scale, codeStartLine)
	if slideOpts != nil && slideOpts.Code != nil {
		cp := make(map[string]func(*markdown.CodeBlockView), len(slideOpts.Code))
		for k, fn := range slideOpts.Code {
			if k != "carousel" {
				cp[k] = fn
			}
		}
		slideOpts.Code = cp
	}

	card := ui.Column().Role(ui.RoleRegion).Label("Carousel").Focusable().Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Overflow(s.Clip),
	)
	card.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 {
			return false
		}
		if ev.Key == ui.KeyLeft {
			step(-1)
			return true
		}
		if ev.Key == ui.KeyRight {
			step(1)
			return true
		}
		return false
	})

	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 10),
			s.Align(s.Center),
			s.Gap(6),
			s.BorderWidth(0, 0, ct.BorderWidth, 0),
			s.BorderColor(ct.HairlineSubtle),
		).Children(func() {
			chatGhostIconButton(
				ct,
				icons.ChevronLeft,
				t.T(i18n.KeyChatPreviousImage),
				t.T(i18n.KeyChatPreviousImage),
				func() { step(-1) },
			)
			ui.Spacer()
			ui.Text(func() string {
				slides := slidesMemo.Get()
				if len(slides) == 0 {
					return ""
				}
				cur := activeIdx.Get()
				if cur >= len(slides) {
					cur = len(slides) - 1
				}
				if cur < 0 {
					cur = 0
				}
				return strconv.Itoa(cur+1) + " / " + strconv.Itoa(len(slides))
			}).Style(
				kit.MonoMicroAttrs(t, "1 / 1"),
				s.TextColor(ct.MutedInk),
				s.NoWrap(true),
			)
			ui.Spacer()
			chatGhostIconButton(
				ct,
				icons.ChevronRight,
				t.T(i18n.KeyChatNextImage),
				t.T(i18n.KeyChatNextImage),
				func() { step(1) },
			)
		})

		ui.Box().Label("Carousel slide").Style(
			s.Width(s.Fill),
			s.Padding(12, 14),
		).Children(func() {
			slideIdx := ui.NewMemo(func() int {
				slides := slidesMemo.Get()
				if len(slides) == 0 {
					return -1
				}
				cur := activeIdx.Get()
				if cur >= len(slides) {
					return len(slides) - 1
				}
				if cur < 0 {
					return 0
				}
				return cur
			})
			ui.Dynamic(func() {
				cur := slideIdx.Get()
				if cur < 0 {
					return
				}
				curSlideOpts := slideOpts
				if slideOpts != nil {
					initLine := codeStartLine
					if slides := slidesMemo.Peek(); cur < len(slides) && slides[cur].startLine > 0 {
						initLine = codeStartLine - 1 + slides[cur].startLine
					}
					curSlideOpts = cloneMarkdownOptionsForSlice(t, slideOpts, actions, scale, initLine)
					ui.Watch(func() int {
						slides := slidesMemo.Get()
						if cur < len(slides) && slides[cur].startLine > 0 {
							return codeStartLine - 1 + slides[cur].startLine
						}
						return codeStartLine
					}, func(bl, _ int) {
						bindMarkdownBaseLine(curSlideOpts, bl)
					})
				}
				curText := ui.NewMemo(func() string {
					slides := slidesMemo.Get()
					if cur < len(slides) {
						return slides[cur].text
					}
					return ""
				})
				curDone := ui.NewMemo(func() bool {
					if !b.Open() {
						return true
					}
					slides := slidesMemo.Get()
					return cur < len(slides)-1
				})
				markdown.Stream(curText, curDone, curSlideOpts).Style(s.Width(s.Fill))
			})
		})
	})
}

type chatMarkdownImageRef struct {
	dest    string
	alt     string
	title   string
	pending bool
}

func isImagesOnlyParagraph(in []parser.Inline) ([]chatMarkdownImageRef, bool) {
	var refs []chatMarkdownImageRef
	for k := 0; k < len(in); k = in[k].Next {
		n := &in[k]
		switch n.Kind {
		case parser.Image:
			refs = append(refs, chatMarkdownImageRef{
				dest:    n.Dest,
				alt:     parser.PlainText(in[k+1 : n.Next]),
				title:   n.Title,
				pending: n.Pending,
			})
		case parser.SoftBreak, parser.LineBreak:
		case parser.Text:
			if strings.TrimSpace(n.Text) != "" {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return refs, len(refs) > 0
}

func paragraphMayContainImage(d *parser.Document, src string, idx int) bool {
	b := d.Block(idx)
	return b.Kind == parser.Paragraph &&
		b.Start >= 0 && b.End <= len(src) && b.Start < b.End &&
		strings.Contains(src[b.Start:b.End], "![")
}

func collectDocumentImageRefsWithOffset(d *parser.Document, targetBlock int) ([]chatMarkdownImageRef, int) {
	var all []chatMarkdownImageRef
	offset := 0
	src := d.Source()
	for idx := 0; idx < d.Len(); idx++ {
		if !paragraphMayContainImage(d, src, idx) {
			continue
		}
		if refs, ok := isImagesOnlyParagraph(d.Inlines(idx)); ok {
			if idx == targetBlock {
				offset = len(all)
			}
			all = append(all, refs...)
		}
	}
	return all, offset
}

func markdownImageDimensions(src ui.ImageSource) (float32, float32) {
	switch img := src.(type) {
	case *ui.Bitmap:
		if img == nil {
			return 0, 0
		}
		w, h := img.Size()
		return float32(w), float32(h)
	case *ui.SVG:
		if img == nil {
			return 0, 0
		}
		return img.Size()
	default:
		return 0, 0
	}
}

func buildLightboxImageFromRef(ref chatMarkdownImageRef, src ui.ImageSource) LightboxImage {
	title := strings.TrimSpace(ref.alt)
	if title == "" {
		title = strings.TrimSpace(ref.title)
	}
	path := ""
	if ref.dest != "" && !strings.Contains(ref.dest, "://") && !strings.HasPrefix(ref.dest, "data:") {
		path = strings.TrimPrefix(ref.dest, "file:")
	}
	if title == "" && path != "" {
		title = filepath.Base(path)
	}
	if title == "" {
		title = "Image"
	}
	w, h := markdownImageDimensions(src)
	return LightboxImage{
		Title:     title,
		Path:      path,
		Source:    src,
		NaturalW:  w,
		NaturalH:  h,
		sourceURL: ref.dest,
		fullRes:   src != nil,
	}
}

type lightboxGalleryTracker struct {
	mu     sync.Mutex
	gen    uint64
	unsubs []func()
}

var (
	sessionLightboxGalleryMu sync.Mutex
	sessionLightboxGalleries = make(map[weak.Pointer[SessionState]]*lightboxGalleryTracker)
)

func cleanupSessionLightboxGallery(wp weak.Pointer[SessionState]) {
	sessionLightboxGalleryMu.Lock()
	delete(sessionLightboxGalleries, wp)
	sessionLightboxGalleryMu.Unlock()
}

func getSessionLightboxGalleryTracker(st *SessionState, create bool) *lightboxGalleryTracker {
	if st == nil {
		return nil
	}
	wp := weak.Make(st)
	sessionLightboxGalleryMu.Lock()
	tr := sessionLightboxGalleries[wp]
	created := false
	if tr == nil && create {
		tr = &lightboxGalleryTracker{}
		sessionLightboxGalleries[wp] = tr
		created = true
	}
	sessionLightboxGalleryMu.Unlock()
	if created {
		runtime.AddCleanup(st, cleanupSessionLightboxGallery, wp)
	}
	return tr
}

func beginSessionLightboxGallery(st *SessionState) (uint64, func(func())) {
	tr := getSessionLightboxGalleryTracker(st, true)
	if tr == nil {
		return 0, func(func()) {}
	}
	tr.mu.Lock()
	tr.gen++
	gen := tr.gen
	old := tr.unsubs
	tr.unsubs = nil
	tr.mu.Unlock()
	for _, fn := range old {
		if fn != nil {
			fn()
		}
	}
	return gen, func(unsub func()) {
		if unsub == nil {
			return
		}
		tr.mu.Lock()
		if tr.gen == gen {
			tr.unsubs = append(tr.unsubs, unsub)
			tr.mu.Unlock()
			return
		}
		tr.mu.Unlock()
		unsub()
	}
}

func resetSessionLightboxGallery(st *SessionState) {
	tr := getSessionLightboxGalleryTracker(st, false)
	if tr == nil {
		return
	}
	tr.mu.Lock()
	tr.gen++
	old := tr.unsubs
	tr.unsubs = nil
	tr.mu.Unlock()
	for _, fn := range old {
		if fn != nil {
			fn()
		}
	}
}

func resetSessionLightboxGalleryIfGen(st *SessionState, gen uint64) {
	if gen == 0 {
		return
	}
	tr := getSessionLightboxGalleryTracker(st, false)
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if tr.gen != gen {
		tr.mu.Unlock()
		return
	}
	tr.gen++
	old := tr.unsubs
	tr.unsubs = nil
	tr.mu.Unlock()
	for _, fn := range old {
		if fn != nil {
			fn()
		}
	}
}

func isSessionLightboxGalleryGen(st *SessionState, gen uint64) bool {
	if gen == 0 {
		return false
	}
	tr := getSessionLightboxGalleryTracker(st, false)
	if tr == nil {
		return false
	}
	tr.mu.Lock()
	ok := tr.gen == gen
	tr.mu.Unlock()
	return ok
}

func renderChatMarkdownImageBlock(
	t kit.Tokens,
	opts *markdown.Options,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	if d == nil || !paragraphMayContainImage(d, d.Source(), i) {
		return false
	}
	refs, ok := isImagesOnlyParagraph(d.Inlines(i))
	if !ok {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	c := ui.Current()
	docRefs, blockOffset := collectDocumentImageRefsWithOffset(d, i)

	var ownedState *SessionState
	var ownedGen uint64
	ui.OnCleanup(func() {
		if ownedState == nil || ownedGen == 0 {
			return
		}
		if ownedState.Lightbox == nil || ownedState.Lightbox.Peek() == nil || ownedState.Lightbox.Peek().galleryGen != ownedGen {
			resetSessionLightboxGalleryIfGen(ownedState, ownedGen)
		}
	})

	openImage := func(localIdx int, clicked chatMarkdownImageRef, clickedSrc ui.ImageSource) {
		st := lookupMarkdownLightboxState(opts)
		if st == nil {
			return
		}
		if len(docRefs) <= 1 {
			resetSessionLightboxGallery(st)
			ownedState = nil
			ownedGen = 0
			lb := buildLightboxImageFromRef(clicked, clickedSrc)
			st.OpenLightbox(&lb)
			return
		}
		gen, addUnsub := beginSessionLightboxGallery(st)
		ownedState = st
		ownedGen = gen
		activeIdx := blockOffset + localIdx
		if activeIdx < 0 || activeIdx >= len(docRefs) {
			activeIdx = 0
		}
		gallery := make([]LightboxImage, 0, len(docRefs))
		missing := make([]int, 0)
		for idx, ref := range docRefs {
			var src ui.ImageSource
			if idx == activeIdx && clickedSrc != nil {
				src = clickedSrc
			} else if cache != nil {
				src = cache.Get(ref.dest)
			}
			if src == nil && ref.dest != "" && !ref.pending {
				missing = append(missing, idx)
			}
			item := buildLightboxImageFromRef(ref, src)
			item.galleryGen = gen
			gallery = append(gallery, item)
		}
		st.OpenLightboxGallery(gallery, activeIdx)
		if cache == nil || len(missing) == 0 {
			return
		}
		wantLen := len(gallery)
		for _, mIdx := range missing {
			gi := mIdx
			ref := docRefs[gi]
			applyLoaded := func(src ui.ImageSource) {
				if src == nil || !isSessionLightboxGalleryGen(st, gen) || st.Lightbox == nil || st.Gallery == nil {
					return
				}
				curLB := st.Lightbox.Peek()
				if curLB == nil || curLB.galleryGen != gen {
					return
				}
				curGal := st.Gallery.Peek()
				if len(curGal) != wantLen || curGal[gi].galleryGen != gen || curGal[gi].sourceURL != ref.dest {
					return
				}
				updated := slices.Clone(curGal)
				item := buildLightboxImageFromRef(ref, src)
				item.galleryGen = gen
				updated[gi] = item
				st.Gallery.Set(updated)
				if st.LightboxIndex != nil && st.LightboxIndex.Peek() == gi {
					chosen := updated[gi]
					st.Lightbox.Set(&chosen)
				}
			}
			existing, unsub := cache.subscribeOrGet(ref.dest, func(src ui.ImageSource) {
				if c != nil {
					c.Post(func() { applyLoaded(src) })
				}
			})
			addUnsub(unsub)
			if existing != nil {
				applyLoaded(existing)
				continue
			}
			if loadImage != nil && cache.beginLoad(ref.dest) {
				dest := ref.dest
				go func() {
					src, err := loadImage(dest)
					cache.endLoad(dest)
					if err != nil || src == nil {
						return
					}
					releaseDecodedBitmapPixels(src)
					cache.Put(dest, src)
				}()
			}
		}
	}

	ui.Column().Style(s.Gap(8), s.Align(s.Start), s.Width(s.Fill)).Children(func() {
		for localIdx, ref := range refs {
			idx := localIdx
			item := ref
			imgSig := ui.NewSignal[ui.ImageSource](nil)
			alive := true
			var initial ui.ImageSource
			var unsub func()
			if cache != nil && item.dest != "" && !item.pending {
				initial, unsub = cache.subscribeOrGet(item.dest, func(src ui.ImageSource) {
					if c != nil {
						c.Post(func() {
							if alive {
								imgSig.Set(src)
							}
						})
					}
				})
				if initial != nil {
					imgSig.OwnedWrite().Set(initial)
				}
			}
			ui.OnCleanup(func() {
				alive = false
				if unsub != nil {
					unsub()
				}
			})
			if initial == nil && !item.pending && item.dest != "" && loadImage != nil {
				if cache == nil || cache.beginLoad(item.dest) {
					dest := item.dest
					go func() {
						src, err := loadImage(dest)
						if cache != nil {
							cache.endLoad(dest)
						}
						if err != nil || src == nil {
							return
						}
						releaseDecodedBitmapPixels(src)
						if cache != nil {
							cache.Put(dest, src)
							return
						}
						if c != nil {
							c.Post(func() {
								if alive {
									imgSig.Set(src)
								}
							})
						}
					}()
				}
			}

			tip := strings.TrimSpace(item.title)
			if tip == "" {
				tip = strings.TrimSpace(item.alt)
			}
			ariaLabel := "View image"
			if tip != "" {
				ariaLabel = "View image: " + tip
			} else {
				tip = t.T(i18n.KeyChatViewImage)
			}

			ui.Show(func() bool { return imgSig.Get() != nil }, func() {
				shown := func() ui.ImageSource {
					if v := imgSig.Get(); v != nil {
						return v
					}
					return imgSig.Peek()
				}
				zp := kit.NewZoomPan(kit.ZoomPanConfig{})
				shell := ui.Box().Style(
					s.Position(s.Relative),
					s.MaxWidth(s.Percent(100)),
					s.MaxHeight(markdownImageMaxHeightPX),
					s.Radius(ChatRadiusMD),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Overflow(s.Clip),
				)
				shell.Children(func() {
					var btn ui.Element
					btn = ui.Box().Role(ui.RoleButton).Label(ariaLabel).Tooltip(tip).Focusable().Style(
						s.MaxWidth(s.Percent(100)),
						s.MaxHeight(markdownImageMaxHeightPX),
						s.Overflow(s.Clip),
						ct.focusRingAttr(),
						s.Dynamic(func() s.Attr {
							v := zp.State.Get()
							b := btn.Bounds()
							cursor := s.CursorPointer
							if zp.Dragging.Get() {
								cursor = s.CursorGrabbing
							} else if mx, my := kit.ZoomPanLimits(v.Scale, b.W, b.H, b.W, b.H, 0); mx > 0.5 || my > 0.5 {
								cursor = s.CursorGrab
							}
							return s.Of(s.Cursor(cursor))
						}),
					)
					btn.OnScroll(func(ev ui.ScrollEvent) bool {
						b := btn.Bounds()
						return zp.HandleScroll(ev, b.W, b.H, b.W, b.H)
					})
					btn.OnPinch(func(p ui.Pinch) {
						b := btn.Bounds()
						zp.HandlePinch(p, b.W, b.H, b.W, b.H)
					})
					btn.OnPointer(func(ev ui.PointerEvent) {
						b := btn.Bounds()
						zp.HandlePointer(ev, b.W, b.H, b.W, b.H)
					})
					btn.OnClick(func() {
						if zp.ConsumeClickSuppression() || zp.IsModified() {
							return
						}
						openImage(idx, item, imgSig.Peek())
					})
					btn.Children(func() {
						ui.Image(shown).Fit(ui.Contain).Label(item.alt).Style(
							s.MaxWidth(s.Percent(100)),
							s.MaxHeight(markdownImageMaxHeightPX),
							s.Dynamic(func() s.Attr {
								v := zp.State.Get()
								sc := v.Scale
								if sc <= 0 {
									sc = 1
								}
								attrs := []s.Attr{s.Translate(v.X, v.Y), s.Scale(sc)}
								if w, h := markdownImageDimensions(shown()); w > 0 && h > 0 {
									attrs = append(attrs, s.Height(s.Auto), s.AspectRatio(w/h))
								}
								return s.Of(attrs...)
							}),
						)
					})
					kit.RenderZoomOverlay(
						t,
						zp,
						t.T(i18n.KeyPreviewResetZoomTo100),
						t.T(i18n.KeyDeclarativeZoomLightbox),
						func() { openImage(idx, item, imgSig.Peek()) },
					)
				})
			}, func() {
				fallback := strings.TrimSpace(item.alt)
				if fallback == "" {
					fallback = t.T(i18n.KeyChatImage)
				}
				chip := ui.Row().Role(ui.RoleButton).Label(ariaLabel).Focusable().Style(
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(6, 10),
					s.Radius(ChatRadiusMD),
					s.Background(ct.CodeBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorPointer),
					ct.focusRingAttr(),
				)
				chip.OnClick(func() {
					openImage(idx, item, nil)
				})
				chip.Children(func() {
					icons.Render(icons.Image, 14)
					ui.Text(fallback).Style(ct.sansStyle(ct.CaptionSize, s.Regular), s.SingleLine(true))
				})
			})
		}
	})
	return true
}

func buildMarkdownLinkPreview(
	t kit.Tokens,
	opts *markdown.Options,
	cache *ImageLRU,
	dest string,
) func(tip ui.Element) {
	if cache == nil || dest == "" {
		return nil
	}
	target := strings.TrimPrefix(dest, "neowarp-file:")
	src := cache.Get(target)
	if src == nil {
		src = cache.Get(dest)
	}
	if src == nil {
		return nil
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	name := filepath.Base(target)
	return func(tip ui.Element) {
		tip.Style(ct.popoverCardMotionStyle(0, 240, ui.SideTop, s.Center)...).Style(s.Padding(6), s.Gap(4))
		ui.Image(func() ui.ImageSource { return src }).Fit(ui.Contain).Style(
			s.MaxWidth(220),
			s.MaxHeight(160),
			s.Radius(ChatRadiusSM),
		)
		if name != "" && name != "." {
			ui.Text(name).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.SingleLine(true),
			)
		}
	}
}
