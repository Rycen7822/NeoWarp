package livestream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	localHTTPTimeout       = 2 * time.Second
	maxLocalHTTPBytes      = 512 * 1024
	maxLocalHTTPHeaderSize = 64 * 1024
)

var (
	// ErrLoopbackHTTPDisabled is returned when http.get_local is blocked by Policy.
	ErrLoopbackHTTPDisabled = errors.New("livestream: http.get_local is disabled by policy")
	// ErrNonLoopbackAddress is returned when a target URL or resolved IP is not loopback.
	ErrNonLoopbackAddress = errors.New("livestream: non-loopback address blocked")
	// ErrRedirectBlocked is returned when a loopback HTTP endpoint attempts a redirect.
	ErrRedirectBlocked = errors.New("livestream: redirects are forbidden for http.get_local")
)

func newLoopbackTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout: localHTTPTimeout,
		Control: loopbackDialControl,
	}
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		ResponseHeaderTimeout:  localHTTPTimeout,
		MaxResponseHeaderBytes: maxLocalHTTPHeaderSize,
		MaxIdleConns:           8,
		MaxIdleConnsPerHost:    4,
		IdleConnTimeout:        30 * time.Second,
	}
}

func loopbackDialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Addr().Zone() != "" || !ap.Addr().Unmap().IsLoopback() {
		return ErrNonLoopbackAddress
	}
	return nil
}

func validateLoopbackURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("livestream: url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("livestream: invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("livestream: unsupported url scheme %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("livestream: embedded credentials are forbidden in url")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, errors.New("livestream: url host is required")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || !ip.Unmap().IsLoopback() {
			return nil, fmt.Errorf("%w: %s", ErrNonLoopbackAddress, host)
		}
		return u, nil
	}
	if !strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return nil, fmt.Errorf("%w: %s", ErrNonLoopbackAddress, host)
	}
	return u, nil
}

func (r *Registry) executeLocalHTTP(
	ctx context.Context,
	args map[string]any,
	policy Policy,
) (any, error) {
	if !policy.LoopbackHTTPEnabled {
		return nil, ErrLoopbackHTTPDisabled
	}
	rawURL, err := argString(args, "url", true)
	if err != nil {
		return nil, err
	}
	u, err := validateLoopbackURL(rawURL)
	if err != nil {
		return nil, err
	}
	format, err := argString(args, "format", false)
	if err != nil {
		return nil, err
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "" && format != "json" && format != "prometheus" {
		return nil, fmt.Errorf("livestream: unsupported http.get_local format %q", format)
	}
	metricsFilter, err := argStringSlice(args, "metrics")
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, localHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("livestream: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json, text/plain;q=0.9")
	req.Header.Set("User-Agent", "NeoWarp-LiveStream/1.0")

	client := &http.Client{
		Transport: r.httpTransport,
		Timeout:   localHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirectBlocked
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("livestream: http.get_local: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("livestream: http.get_local status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLocalHTTPBytes+1))
	if err != nil {
		return nil, fmt.Errorf("livestream: read body: %w", err)
	}
	if len(body) > maxLocalHTTPBytes {
		return nil, fmt.Errorf("livestream: http.get_local response exceeds %d-byte limit", maxLocalHTTPBytes)
	}

	effFormat := format
	if effFormat == "" {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		trimmed := bytes.TrimSpace(body)
		if strings.Contains(ct, "application/json") ||
			(len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')) {
			effFormat = "json"
		} else {
			effFormat = "prometheus"
		}
	}

	now := r.now()
	var res map[string]any
	switch effFormat {
	case "json":
		res, err = parseLocalHTTPJSON(u.String(), resp.StatusCode, body, metricsFilter, now)
	case "prometheus":
		res, err = parseLocalHTTPPrometheus(u.String(), resp.StatusCode, body, metricsFilter, now)
	default:
		return nil, fmt.Errorf("livestream: unsupported http.get_local format %q", effFormat)
	}
	if err != nil {
		return nil, err
	}
	r.recordLocalHTTPSeries(res, u.String(), effFormat, metricsFilter, now, policy.DefaultMaxPoints)
	return res, nil
}

func (r *Registry) recordLocalHTTPSeries(
	res map[string]any,
	targetURL, format string,
	metricsFilter []string,
	now time.Time,
	maxPoints int,
) {
	sorted := make([]string, 0, len(metricsFilter))
	for _, m := range metricsFilter {
		if k := strings.TrimSpace(m); k != "" {
			sorted = append(sorted, k)
		}
	}
	slices.Sort(sorted)
	key := strings.Join([]string{"http", targetURL, format, strings.Join(sorted, ",")}, "\x00")
	entry, err := r.getOrCreateEntry(key, func() (*cachedEntry, error) {
		return &cachedEntry{httpSeries: newSeriesBuffer("__ts", nil, "", nil)}, nil
	})
	if err != nil {
		return
	}
	metrics, _ := res["metrics"].(map[string]any)
	point := make(map[string]any, len(metrics)+1)
	for k, v := range metrics {
		point[k] = v
	}
	point["__ts"] = now.Format("15:04:05")

	entry.mu.Lock()
	entry.httpSeries.AddPoint(point, now)
	snap := entry.httpSeries.Snapshot("live", targetURL, now, maxPoints, 0)
	entry.mu.Unlock()

	latestCopy := make(map[string]any, len(metrics))
	for k, v := range metrics {
		latestCopy[k] = v
	}
	res["latest"] = latestCopy
	res["labels"] = snap["labels"]
	res["columns"] = snap["columns"]
}

func parseLocalHTTPJSON(
	targetURL string,
	statusCode int,
	body []byte,
	metricsFilter []string,
	now time.Time,
) (map[string]any, error) {
	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("livestream: decode json response: %w", err)
	}
	var metricsOut map[string]any
	if m, ok := parsed.(map[string]any); ok {
		if len(metricsFilter) > 0 {
			filtered := filterJSONMetrics(m, metricsFilter)
			parsed = filtered
			metricsOut = filtered
		} else {
			metricsOut = m
		}
	} else {
		metricsOut = map[string]any{}
	}
	return map[string]any{
		"status":      "live",
		"url":         targetURL,
		"status_code": float64(statusCode),
		"format":      "json",
		"updated_at":  now.Format("15:04:05"),
		"data":        parsed,
		"metrics":     metricsOut,
	}, nil
}

func filterJSONMetrics(src map[string]any, keys []string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, rawKey := range keys {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			continue
		}
		if val, ok := src[k]; ok {
			out[k] = val
			continue
		}
		if strings.Contains(k, ".") {
			if val, ok := lookupDotPath(src, strings.Split(k, ".")); ok {
				out[k] = val
			}
		}
	}
	return out
}

func lookupDotPath(cur any, parts []string) (any, bool) {
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[p]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func parseLocalHTTPPrometheus(
	targetURL string,
	statusCode int,
	body []byte,
	metricsFilter []string,
	now time.Time,
) (map[string]any, error) {
	var allow map[string]struct{}
	if len(metricsFilter) > 0 {
		allow = make(map[string]struct{}, len(metricsFilter))
		for _, m := range metricsFilter {
			if name := strings.TrimSpace(m); name != "" {
				allow[name] = struct{}{}
			}
		}
	}

	metrics := make(map[string]any)
	samples := make([]any, 0)
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), maxLocalHTTPBytes+1)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		name, labels, val, ok := parsePrometheusSampleLine(line)
		if !ok {
			continue
		}
		if allow != nil {
			if _, keep := allow[name]; !keep {
				continue
			}
		}
		if _, exists := metrics[name]; !exists || len(labels) == 0 {
			metrics[name] = val
		}
		samples = append(samples, map[string]any{
			"name":   name,
			"labels": labels,
			"value":  val,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("livestream: scan prometheus metrics: %w", err)
	}

	return map[string]any{
		"status":       "live",
		"url":          targetURL,
		"status_code":  float64(statusCode),
		"format":       "prometheus",
		"updated_at":   now.Format("15:04:05"),
		"metrics":      metrics,
		"samples":      samples,
		"metric_count": float64(len(samples)),
	}, nil
}

func parsePrometheusSampleLine(line string) (string, map[string]any, float64, bool) {
	n := len(line)
	i := 0
	for i < n && isPromMetricChar(line[i]) {
		i++
	}
	if i == 0 {
		return "", nil, 0, false
	}
	name := line[:i]
	labels := make(map[string]any)
	if i < n && line[i] == '{' {
		closeIdx := findPromLabelClose(line, i+1)
		if closeIdx < 0 {
			return "", nil, 0, false
		}
		parsePromLabels(line[i+1:closeIdx], labels)
		i = closeIdx + 1
	}
	if i >= n || (line[i] != ' ' && line[i] != '\t') {
		return "", nil, 0, false
	}
	rest := strings.TrimSpace(line[i:])
	if rest == "" {
		return "", nil, 0, false
	}
	valToken := rest
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		valToken = rest[:sp]
	}
	val, err := strconv.ParseFloat(valToken, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return "", nil, 0, false
	}
	return name, labels, val, true
}

func isPromMetricChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == ':'
}

func findPromLabelClose(s string, start int) int {
	inQuote := false
	for i := start; i < len(s); i++ {
		if inQuote {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == '"' {
				inQuote = false
			}
			continue
		}
		if s[i] == '"' {
			inQuote = true
			continue
		}
		if s[i] == '}' {
			return i
		}
	}
	return -1
}

func parsePromLabels(raw string, dst map[string]any) {
	n := len(raw)
	for i := 0; i < n; {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == ',') {
			i++
		}
		eq := strings.IndexByte(raw[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(raw[i : i+eq])
		i += eq + 1
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n || raw[i] != '"' {
			break
		}
		i++
		var val strings.Builder
		for i < n && raw[i] != '"' {
			if raw[i] == '\\' && i+1 < n {
				switch raw[i+1] {
				case 'n':
					val.WriteByte('\n')
				case '"':
					val.WriteByte('"')
				case '\\':
					val.WriteByte('\\')
				default:
					val.WriteByte(raw[i+1])
				}
				i += 2
				continue
			}
			val.WriteByte(raw[i])
			i++
		}
		if i < n && raw[i] == '"' {
			i++
		}
		if key != "" {
			dst[key] = val.String()
		}
	}
}
