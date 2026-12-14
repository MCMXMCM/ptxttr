package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	nostr "fiatjaf.com/nostr"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

const (
	defaultBlossom       = "https://blossom.primal.net"
	imageLimit           = 10 << 20
	pixelLimit           = 24_000_000
	remoteJPEGLimit      = 25 << 20
	remoteJPEGPixelLimit = 64_000_000
)

func validServer(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && validLink(raw) && u.Scheme == "https" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func pictureURLs(ev nostrx.Event) []string {
	var out []string
	add := func(raw string) {
		if len(out) < 100 && strings.HasPrefix(raw, "https://") && validLink(raw) && !slices.Contains(out, raw) {
			out = append(out, raw)
		}
	}
	for _, raw := range findLinks(ev.Content) {
		u, _ := url.Parse(raw)
		switch strings.ToLower(filepath.Ext(u.Path)) {
		case ".jpeg", ".jpg", ".gif", ".png", ".webp":
			add(raw)
		}
	}
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "url":
			if strings.HasPrefix(ev.FirstTagValue("m"), "image/") {
				add(tag[1])
			}
		case "image", "thumb":
			add(tag[1])
		case "imeta":
			var raw, mime string
			for _, part := range tag[1:] {
				if value, ok := strings.CutPrefix(part, "url "); ok {
					raw = value
				}
				if value, ok := strings.CutPrefix(part, "m "); ok {
					mime = value
				}
			}
			if strings.HasPrefix(mime, "image/") || slices.Contains([]string{"", "jpg", "jpeg", "png", "webp", "gif"}, strings.ToLower(mime)) {
				add(raw)
			}
		}
	}
	return out
}

// Resolve and check every destination at dial time, including redirects.
func mediaClient() *http.Client {
	tr := httpx.PublicMediaTransport()
	tr.MaxResponseHeaderBytes = 64 << 10
	return &http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || via[0].Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}

func imageBytes(r io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, errors.New("could not read image")
	}
	if len(data) > limit {
		return nil, fmt.Errorf("image exceeds %d MiB", limit>>20)
	}
	return data, nil
}

func checkedImage(data []byte, remote bool) (image.Config, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || !slices.Contains([]string{"jpeg", "png", "webp", "gif"}, format) {
		return cfg, "", errors.New("choose a JPEG, PNG, WebP or GIF image")
	}
	pixels, limit := pixelLimit, imageLimit
	if remote && format == "jpeg" {
		pixels, limit = remoteJPEGPixelLimit, remoteJPEGLimit
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > pixels/cfg.Height || max(cfg.Width, cfg.Height) > 16384 || len(data) > limit {
		return cfg, "", errors.New("image exceeds size or pixel limit")
	}
	return cfg, format, nil
}

func decodePicture(data []byte) (image.Image, string, error) {
	_, format, err := checkedImage(data, false)
	if err != nil {
		return nil, "", err
	}
	pic, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", errors.New("could not decode image")
	}
	return pic, "image/" + format, nil
}

// High-resolution JPEGs can require hundreds of MB during decoding. Hold
// the slot through downsampling so only small images enter the LRU cache.
var largePhoto = make(chan struct{}, 1)

func fetchPicture(ctx context.Context, client *http.Client, raw string) (image.Image, error) {
	if !validLink(raw) || !strings.HasPrefix(raw, "https://") {
		return nil, errors.New("expected HTTPS image")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "image/png,image/jpeg,image/webp,image/gif")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength > remoteJPEGLimit {
		return nil, errors.New("image unavailable")
	}
	data, err := imageBytes(resp.Body, remoteJPEGLimit)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cfg, _, err := checkedImage(data, true)
	if err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > 8_000_000 {
		select {
		case largePhoto <- struct{}{}:
			defer func() { <-largePhoto }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	pic, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := pic.Bounds()
	if long := max(b.Dx(), b.Dy()); long > 1200 {
		scaled := image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*1200/long), max(1, b.Dy()*1200/long)))
		draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), pic, b, draw.Src, nil)
		pic = scaled
	}
	return pic, nil
}

type attachment struct {
	name, mime, hash, size string
	data                   []byte
	uploaded               string
}

func readAttachment(path string) (attachment, error) {
	path = strings.TrimSpace(path)
	if len(path) > 1 && (path[0] == '"' || path[0] == 39) && path[len(path)-1] == path[0] {
		path = path[1 : len(path)-1]
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return attachment{}, errors.New("home directory unavailable")
		}
		path = filepath.Join(home, path[2:])
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return attachment{}, errors.New("choose a regular image file")
	}
	if info.Size() > imageLimit {
		return attachment{}, errors.New("image exceeds 10 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return attachment{}, errors.New("cannot open image")
	}
	defer file.Close()
	data, err := imageBytes(file, imageLimit)
	if err != nil {
		return attachment{}, err
	}
	pic, mime, err := decodePicture(data)
	if err != nil {
		return attachment{}, err
	}
	b := pic.Bounds()
	return attachment{name: singleLine(filepath.Base(path)), mime: mime, data: data, hash: fmt.Sprintf("%x", sha256.Sum256(data)), size: fmt.Sprintf("%dx%d", b.Dx(), b.Dy())}, nil
}

// BUD-02 upload with a short-lived BUD-11 authorization bound to the host
// and file. Never forward the signed token or file to a redirect target.
func upload(ctx context.Context, client *http.Client, server string, k *signingKey, a attachment) (string, error) {
	if !validServer(server) {
		return "", errors.New("invalid Blossom server")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(server, "/")+"/upload", bytes.NewReader(a.data))
	if err != nil {
		return "", errors.New("invalid upload URL")
	}
	now := nostr.Now()
	auth := nostr.Event{Kind: 24242, CreatedAt: now, Content: "Upload image", Tags: nostr.Tags{
		{"t", "upload"}, {"server", strings.ToLower(req.URL.Hostname())}, {"x", a.hash}, {"expiration", strconv.FormatInt(int64(now)+120, 10)},
	}}
	if err := k.sign(&auth); err != nil {
		return "", errors.New("could not authorize upload")
	}
	signed, err := json.Marshal(auth)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Nostr "+base64.RawURLEncoding.EncodeToString(signed))
	req.Header.Set("Content-Type", a.mime)
	req.Header.Set("X-SHA-256", a.hash)
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("could not reach Blossom server")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("Blossom upload failed (HTTP %d)", resp.StatusCode)
	}
	var blob struct{ URL, SHA256 string }
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&blob) != nil || blob.SHA256 != a.hash || !validLink(blob.URL) || !strings.HasPrefix(blob.URL, "https://") || strings.Contains(strings.ToLower(blob.URL), "nsec1") {
		return "", errors.New("invalid image URL or SHA-256 mismatch")
	}
	return blob.URL, nil
}
