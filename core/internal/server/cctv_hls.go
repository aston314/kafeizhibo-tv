package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	cctvMediaTimeout = 30 * time.Second
	cctvSessionTTL   = 45 * time.Minute
	cctvAssetTTL     = 12 * time.Minute
	cctvMaxSessions  = 8
	cctvMaxAssets    = 512
	cctvMaxPlaylist  = 2 << 20
	cctvMaxSegment   = 12 << 20
)

var cctvURIAttribute = regexp.MustCompile(`(?i)(URI\s*=\s*)(?:"([^"]*)"|'([^']*)'|([^,]*))`)

type cctvMediaSession struct {
	manifest    string
	assets      map[string]cctvMediaAsset
	lastUsed    time.Time
	headers     http.Header
	passthrough bool
}

type cctvMediaAsset struct {
	url      string
	lastUsed time.Time
}

func (s *Server) createCCTVMediaSession(manifest string) (string, error) {
	return s.createCCTVMediaSessionWithOptions(manifest, nil, false)
}

// Ordinary HLS and the older transformed route must never share a video transform.
func (s *Server) createCCTVMediaSessionWithOptions(manifest string, headers http.Header, passthrough bool) (string, error) {
	if err := validateCCTVSessionURL(manifest, passthrough); err != nil {
		return "", err
	}
	tokenBytes := make([]byte, 18)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	now := time.Now()
	session := &cctvMediaSession{
		manifest:    manifest,
		assets:      make(map[string]cctvMediaAsset),
		lastUsed:    now,
		headers:     headers.Clone(),
		passthrough: passthrough,
	}

	s.tvMu.Lock()
	if s.tvSessions == nil {
		s.tvSessions = make(map[string]*cctvMediaSession)
	}
	for id, current := range s.tvSessions {
		if now.Sub(current.lastUsed) > cctvSessionTTL {
			delete(s.tvSessions, id)
		}
	}
	if len(s.tvSessions) >= cctvMaxSessions {
		var oldestID string
		var oldest time.Time
		for id, current := range s.tvSessions {
			if oldestID == "" || current.lastUsed.Before(oldest) {
				oldestID, oldest = id, current.lastUsed
			}
		}
		delete(s.tvSessions, oldestID)
	}
	s.tvSessions[token] = session
	s.tvMu.Unlock()

	return "/media/cctv/" + token + "/manifest", nil
}

func validateCCTVMediaURL(value string) error {
	return validateCCTVSessionURL(value, false)
}

func validateCCTVSessionURL(value string, passthrough bool) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return errors.New("invalid CCTV media URL")
	}
	if parsed.Scheme == "https" {
		return nil
	}
	// The TV API also supplies official HTTP-only CDN endpoints. Keep this
	// exception scoped to ordinary TV HLS; the original route remains HTTPS.
	if passthrough && parsed.Scheme == "http" && parsed.Port() == "" &&
		strings.HasSuffix(strings.ToLower(parsed.Hostname()), ".cctv.cn") {
		return nil
	}
	return errors.New("invalid CCTV media URL")
}

func validateCCTVReferenceURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("invalid CCTV media URL")
	}
	return nil
}

func (s *Server) tvMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/media/cctv/"), "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		http.NotFound(w, r)
		return
	}
	remoteURL, headers, passthrough, ok := s.cctvAssetRequest(parts[0], parts[1])
	if !ok {
		http.Error(w, "CCTV stream expired; reopen the channel", http.StatusGone)
		return
	}
	if !passthrough && r.Header.Get("Range") != "" {
		http.Error(w, "range requests are not supported for CCTV media", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if passthrough && s.ysp != nil && headers.Get("APPID") != "" {
		s.ysp.lastActive.Store(time.Now().Unix())
	}

	ctx, cancel := context.WithTimeout(r.Context(), cctvMediaTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteURL, nil)
	if err != nil {
		http.Error(w, "invalid CCTV media request", http.StatusBadGateway)
		return
	}
	request.Header.Set("Accept", "*/*")
	if !passthrough {
		request.Header.Set("Origin", cctvHost)
		request.Header.Set("Referer", cctvHost+"/")
		request.Header.Set("User-Agent", cctvUserAgent)
	}
	for name, values := range headers {
		request.Header[name] = append([]string(nil), values...)
	}
	request.Header.Set("Accept-Encoding", "identity")
	if passthrough && parts[1] != "manifest" {
		request.Header.Set("Range", r.Header.Get("Range"))
		request.Header.Set("If-Range", r.Header.Get("If-Range"))
	}
	client := *s.mediaClient
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if err := validateCCTVSessionURL(next.URL.String(), passthrough); err != nil || len(via) >= 5 {
			return http.ErrUseLastResponse
		}
		if previousRedirect != nil && !passthrough {
			if err := previousRedirect(next, via); err != nil {
				return err
			}
		}
		if len(via) > 0 && !sameCCTVMediaOrigin(via[0].URL, next.URL) {
			for name := range headers {
				next.Header.Del(name)
			}
		}
		return nil
	}
	response, err := client.Do(request)
	if err != nil {
		http.Error(w, "CCTV media request failed", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.Request == nil || validateCCTVSessionURL(response.Request.URL.String(), passthrough) != nil {
		http.Error(w, "insecure CCTV media redirect", http.StatusBadGateway)
		return
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if passthrough && (response.StatusCode == 401 || response.StatusCode == 403 ||
			response.StatusCode == 404 || response.StatusCode == 410 || response.StatusCode == 416) {
			if s.ysp != nil && response.StatusCode != 416 {
				if manifest, found := s.cctvAssetURL(parts[0], "manifest"); found {
					invalidationCtx, done := context.WithTimeout(r.Context(), 100*time.Millisecond)
					s.ysp.invalidate(invalidationCtx, manifest)
					done()
				}
			}
			http.Error(w, "CCTV media source unavailable", response.StatusCode)
			return
		}
		http.Error(w, "CCTV media source unavailable", http.StatusBadGateway)
		return
	}
	limit := int64(cctvMaxSegment)
	parsedRemote, _ := url.Parse(remoteURL)
	if strings.EqualFold(parts[1], "manifest") || strings.HasSuffix(strings.ToLower(parsedRemote.Path), ".m3u8") {
		limit = cctvMaxPlaylist
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		http.Error(w, "CCTV media response is invalid or too large", http.StatusBadGateway)
		return
	}
	if isCCTVPlaylist(body) {
		rewritten, err := s.rewriteCCTVPlaylist(parts[0], response.Request.URL.String(), body)
		if err != nil {
			http.Error(w, "CCTV playlist contains an unsupported media URL", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write(rewritten)
		return
	}
	if strings.EqualFold(parts[1], "manifest") {
		http.Error(w, "CCTV source did not return an HLS playlist", http.StatusBadGateway)
		return
	}

	if !passthrough && isMPEGTransportStream(body) {
		decrypted, stats, err := decryptCCTVTransportStream(body)
		if err != nil {
			http.Error(w, "unsupported CCTV video encryption mode", http.StatusBadGateway)
			return
		}
		body = decrypted
		w.Header().Set("X-CCTV-Video-PID", fmt.Sprint(stats.VideoPID))
		w.Header().Set("X-CCTV-Mode", fmt.Sprint(stats.Mode))
		w.Header().Set("X-CCTV-Video-NALs", fmt.Sprint(stats.VideoNALs))
		w.Header().Set("X-CCTV-Decrypted-NALs", fmt.Sprint(stats.DecryptedNALs))
		w.Header().Set("X-CCTV-TEA-Blocks", fmt.Sprint(stats.TEABlocks))
		w.Header().Set("X-CCTV-KeeLoq-Blocks", fmt.Sprint(stats.KeeLoqBlocks))
		w.Header().Set("X-CCTV-Outer-Escape-Bytes", fmt.Sprint(stats.OuterEscapeBytesRemoved))
		w.Header().Set("Content-Type", "video/mp2t")
	} else {
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if passthrough {
		for _, name := range []string{"Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			if value := response.Header.Get(name); value != "" {
				w.Header().Set(name, value)
			}
		}
		if response.StatusCode == http.StatusPartialContent {
			w.WriteHeader(http.StatusPartialContent)
		}
	}
	_, _ = w.Write(body)
}

func (s *Server) cctvAssetURL(token, key string) (string, bool) {
	remote, _, _, ok := s.cctvAssetRequest(token, key)
	return remote, ok
}

func sameCCTVMediaOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func (s *Server) cctvAssetRequest(token, key string) (string, http.Header, bool, bool) {
	now := time.Now()
	s.tvMu.Lock()
	defer s.tvMu.Unlock()
	session := s.tvSessions[token]
	if session == nil || now.Sub(session.lastUsed) > cctvSessionTTL {
		delete(s.tvSessions, token)
		return "", nil, false, false
	}
	session.lastUsed = now
	if key == "manifest" {
		return session.manifest, session.headers.Clone(), session.passthrough, true
	}
	asset, ok := session.assets[key]
	if !ok || now.Sub(asset.lastUsed) > cctvAssetTTL {
		delete(session.assets, key)
		return "", nil, false, false
	}
	asset.lastUsed = now
	session.assets[key] = asset
	// A playlist may reference a different host. Session credentials belong only
	// to the media origin which issued them.
	origin, _ := url.Parse(session.manifest)
	target, _ := url.Parse(asset.url)
	headers := session.headers.Clone()
	if !sameCCTVMediaOrigin(origin, target) {
		headers = nil
	}
	return asset.url, headers, session.passthrough, true
}

func (s *Server) registerCCTVAsset(token, remoteURL string) (string, error) {
	digest := sha256.Sum256([]byte(remoteURL))
	key := hex.EncodeToString(digest[:12])
	now := time.Now()
	s.tvMu.Lock()
	defer s.tvMu.Unlock()
	session := s.tvSessions[token]
	if session == nil || now.Sub(session.lastUsed) > cctvSessionTTL {
		delete(s.tvSessions, token)
		return "", errors.New("CCTV playback session expired")
	}
	if err := validateCCTVSessionURL(remoteURL, session.passthrough); err != nil {
		return "", err
	}
	for assetKey, asset := range session.assets {
		if now.Sub(asset.lastUsed) > cctvAssetTTL {
			delete(session.assets, assetKey)
		}
	}
	if len(session.assets) >= cctvMaxAssets {
		var oldestKey string
		var oldest time.Time
		for assetKey, asset := range session.assets {
			if oldestKey == "" || asset.lastUsed.Before(oldest) {
				oldestKey, oldest = assetKey, asset.lastUsed
			}
		}
		delete(session.assets, oldestKey)
	}
	session.assets[key] = cctvMediaAsset{url: remoteURL, lastUsed: now}
	session.lastUsed = now
	return "/media/cctv/" + token + "/" + key, nil
}

func (s *Server) rewriteCCTVPlaylist(token, playlistURL string, body []byte) ([]byte, error) {
	lines := strings.Split(string(body), "\n")
	for index, original := range lines {
		line := strings.TrimSuffix(original, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			var rewriteErr error
			lines[index], rewriteErr = rewriteCCTVURIAttributes(token, playlistURL, line, s.registerCCTVAsset)
			if rewriteErr != nil {
				return nil, rewriteErr
			}
			continue
		}
		uri := strings.TrimSpace(line)
		if uri == "" {
			continue
		}
		local, err := s.localCCTVURI(token, playlistURL, uri)
		if err != nil {
			return nil, err
		}
		lines[index] = strings.Replace(line, uri, local, 1)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func rewriteCCTVURIAttributes(token, playlistURL, line string, register func(string, string) (string, error)) (string, error) {
	var rewriteErr error
	rewritten := cctvURIAttribute.ReplaceAllStringFunc(line, func(attribute string) string {
		if rewriteErr != nil {
			return attribute
		}
		parts := cctvURIAttribute.FindStringSubmatch(attribute)
		var value, quote string
		switch {
		case parts[2] != "":
			value, quote = parts[2], `"`
		case parts[3] != "":
			value, quote = parts[3], `'`
		default:
			value = strings.TrimSpace(parts[4])
		}
		local, err := resolveAndRegisterCCTVURI(token, playlistURL, value, register)
		if err != nil {
			rewriteErr = err
			return attribute
		}
		return parts[1] + quote + local + quote
	})
	return rewritten, rewriteErr
}

func (s *Server) localCCTVURI(token, playlistURL, reference string) (string, error) {
	return resolveAndRegisterCCTVURI(token, playlistURL, reference, s.registerCCTVAsset)
}

func resolveAndRegisterCCTVURI(token, playlistURL, reference string, register func(string, string) (string, error)) (string, error) {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(strings.TrimSpace(reference))
	if err != nil {
		return "", err
	}
	remote := base.ResolveReference(ref).String()
	if err := validateCCTVReferenceURL(remote); err != nil {
		return "", err
	}
	return register(token, remote)
}

func isCCTVPlaylist(body []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(body), []byte("#EXTM3U"))
}
