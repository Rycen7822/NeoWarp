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
	DefaultImageLRUBytes     int64   = 64 << 20
	markdownImageMaxHeightPX float32 = 384
)

type imageLRUEntry struct {
	url   string
	src   ui.ImageSource
	bytes int64
}

// ImageLRU bounds markdown.Options' internal sync.Map image cache via Options.SetImage(url, nil).
type ImageLRU struct {
	mu         sync.Mutex
	cap        int
	maxBytes   int64
	totalBytes int64
	opts       *markdown.Options
	order      *list.List
	entries    map[string]*list.Element
	subs       map[string]map[int]func(ui.ImageSource)
	nextSub    int
	loading    map[string]bool
}

func NewImageLRU(opts *markdown.Options, capacity int) *ImageLRU {
	if capacity <= 0 {
		capacity = DefaultImageLRUCapacity
	}
	return &ImageLRU{
		cap:      capacity,
		maxBytes: DefaultImageLRUBytes,
		opts:     opts,
		order:    list.New(),
		entries:  make(map[string]*list.Element, capacity),
	}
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
	opts := c.opts
	c.mu.Unlock()
	if opts != nil {
		for _, oldURL := range evicted {
			opts.SetImage(oldURL, nil)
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
	if c == nil {
		return
	}
	c.mu.Lock()
	c.opts = opts
	c.mu.Unlock()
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
	return nil
}

func (c *ImageLRU) subscribe(url string, fn func(ui.ImageSource)) func() {
	if c == nil || url == "" || fn == nil {
		return func() {}
	}
	c.mu.Lock()
	if c.subs == nil {
		c.subs = make(map[string]map[int]func(ui.ImageSource))
	}
	byURL := c.subs[url]
	if byURL == nil {
		byURL = make(map[int]func(ui.ImageSource))
		c.subs[url] = byURL
	}
	id := c.nextSub
	c.nextSub++
	byURL[id] = fn
	c.mu.Unlock()
	return func() {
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
			evicted = append(evicted, ent.url)
		}
		opts := c.opts
		c.mu.Unlock()
		if opts != nil {
			for _, oldURL := range evicted {
				opts.SetImage(oldURL, nil)
			}
		}
		return evicted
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
	opts := c.opts
	var notify []func(ui.ImageSource)
	if m := c.subs[url]; len(m) > 0 {
		notify = make([]func(ui.ImageSource), 0, len(m))
		for _, fn := range m {
			notify = append(notify, fn)
		}
	}
	c.mu.Unlock()

	if opts != nil {
		opts.SetImage(url, src)
		for _, oldURL := range evicted {
			opts.SetImage(oldURL, nil)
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
	return c.order.Len()
}

func (c *ImageLRU) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	urls := make([]string, 0, len(c.entries))
	for u := range c.entries {
		urls = append(urls, u)
	}
	c.order.Init()
	clear(c.entries)
	clear(c.loading)
	clear(c.subs)
	c.totalBytes = 0
	opts := c.opts
	c.mu.Unlock()

	if opts != nil {
		for _, u := range urls {
			opts.SetImage(u, nil)
		}
		unregisterChatMarkdownMeta(opts)
	}
}

type chatMarkdownMeta struct {
	scale     int
	state     *SessionState
	rowID     string
	cache     weak.Pointer[ImageLRU]
	loadImage func(url string) (ui.ImageSource, error)
}

var (
	chatMarkdownMetaMu sync.RWMutex
	chatMarkdownMetas  = make(map[weak.Pointer[markdown.Options]]*chatMarkdownMeta)
)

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
		meta = &chatMarkdownMeta{scale: DefaultFontScale}
		chatMarkdownMetas[wp] = meta
	}
	update(meta)
	chatMarkdownMetaMu.Unlock()
	if created {
		runtime.AddCleanup(opts, cleanupChatMarkdownMeta, wp)
	}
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
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		meta.state = state
	})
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
	updateChatMarkdownMeta(opts, func(meta *chatMarkdownMeta) {
		if cache != nil {
			meta.cache = weak.Make(cache)
		} else {
			meta.cache = weak.Pointer[ImageLRU]{}
		}
		meta.loadImage = loadImage
	})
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
	return meta.state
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

func renderChatSVGFence(t kit.Tokens, opts *markdown.Options, b *markdown.CodeBlockView) {
	ui.Dynamic(func() {
		src := b.Code()
		streaming := b.Open()
		ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
		svgview.View(svgview.Props{
			Tokens:    ct.Tokens,
			Source:    src,
			Streaming: streaming,
			Labels: svgview.Labels{
				Preview:   t.T(i18n.KeyDeclarativePreview),
				Source:    t.T(i18n.KeyDeclarativeSource),
				Copy:      t.T(i18n.KeyDeclarativeCopySource),
				Lightbox:  t.T(i18n.KeyDeclarativeZoomLightbox),
				ResetZoom: t.T(i18n.KeyPreviewResetZoomTo100),
				Warning:   t.T(i18n.KeyDeclarativeSvgUnsupported),
			},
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

func renderChatCarouselFence(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	b *markdown.CodeBlockView,
) {
	activeIdx := ui.NewSignal(0)
	slidesMemo := ui.NewMemoFunc(func() []string {
		return SplitCarouselSlides(b.Code())
	}, slices.Equal)
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))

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

	slideOpts := cloneMarkdownOptions(opts)
	if slideOpts != nil {
		if slideOpts.Code != nil {
			cp := make(map[string]func(*markdown.CodeBlockView), len(slideOpts.Code))
			for k, fn := range slideOpts.Code {
				if k != "carousel" {
					cp[k] = fn
				}
			}
			slideOpts.Code = cp
		}
		registerChatMarkdownMeta(slideOpts, currentMarkdownScale(opts, DefaultFontScale))
		if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(slideOpts, st)
		}
		if cache, loader := lookupMarkdownImageLoader(opts); cache != nil || loader != nil {
			bindMarkdownImageLoader(slideOpts, cache, loader)
			slideOpts.Block = buildChatBlockHandler(t, slideOpts, actions, cache, loader)
		}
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
			ui.Dynamic(func() {
				slides := slidesMemo.Get()
				if len(slides) == 0 {
					return
				}
				cur := activeIdx.Get()
				if cur >= len(slides) {
					cur = len(slides) - 1
				}
				if cur < 0 {
					cur = 0
				}
				markdown.View(slides[cur], slideOpts).Style(s.Width(s.Fill))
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

func collectDocumentImageRefsWithOffset(d *parser.Document, targetBlock int) ([]chatMarkdownImageRef, int) {
	var all []chatMarkdownImageRef
	offset := 0
	for idx := 0; idx < d.Len(); idx++ {
		if d.Block(idx).Kind != parser.Paragraph {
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
		Title:    title,
		Path:     path,
		Source:   src,
		NaturalW: w,
		NaturalH: h,
	}
}

func renderChatMarkdownImageBlock(
	t kit.Tokens,
	opts *markdown.Options,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	if d == nil || d.Block(i).Kind != parser.Paragraph {
		return false
	}
	refs, ok := isImagesOnlyParagraph(d.Inlines(i))
	if !ok {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	c := ui.Current()
	docRefs, blockOffset := collectDocumentImageRefsWithOffset(d, i)

	openImage := func(localIdx int, clicked chatMarkdownImageRef, clickedSrc ui.ImageSource) {
		st := lookupMarkdownLightboxState(opts)
		if st == nil {
			return
		}
		if len(docRefs) <= 1 {
			lb := buildLightboxImageFromRef(clicked, clickedSrc)
			st.OpenLightbox(&lb)
			return
		}
		activeIdx := blockOffset + localIdx
		if activeIdx < 0 || activeIdx >= len(docRefs) {
			activeIdx = 0
		}
		gallery := make([]LightboxImage, 0, len(docRefs))
		for idx, ref := range docRefs {
			var src ui.ImageSource
			if idx == activeIdx && clickedSrc != nil {
				src = clickedSrc
			} else if cache != nil {
				src = cache.Get(ref.dest)
			}
			gallery = append(gallery, buildLightboxImageFromRef(ref, src))
		}
		st.OpenLightboxGallery(gallery, activeIdx)
	}

	ui.Column().Style(s.Gap(8), s.Align(s.Start), s.Width(s.Fill)).Children(func() {
		for localIdx, ref := range refs {
			idx := localIdx
			item := ref
			var initial ui.ImageSource
			if cache != nil && !item.pending {
				initial = cache.Get(item.dest)
			}
			imgSig := ui.NewSignal(initial)
			alive := true
			var unsub func()
			if cache != nil && item.dest != "" && !item.pending {
				unsub = cache.subscribe(item.dest, func(src ui.ImageSource) {
					if c != nil {
						c.Post(func() {
							if alive {
								imgSig.Set(src)
							}
						})
					}
				})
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
