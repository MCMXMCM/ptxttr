package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	nostr "fiatjaf.com/nostr"
	"github.com/charmbracelet/colorprofile"

	"ptxt-nstr/internal/httpx"
	"ptxt-nstr/internal/nostrx"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	pic := image.NewRGBA(image.Rect(0, 0, 10, 6))
	pic.Set(2, 2, color.White)
	var b bytes.Buffer
	if err := png.Encode(&b, pic); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAttachAndUpload(t *testing.T) {
	m := signedModel(t)
	imageData := pngBytes(t)
	hash := fmt.Sprintf("%x", sha256.Sum256(imageData))
	path := filepath.Join(t.TempDir(), "two words.png")
	if err := os.WriteFile(path, imageData, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	pubkey := m.viewer.Pubkey
	url := "https://images.example/" + hash + ".png"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.URL.Path != "/upload" || !bytes.Equal(body, imageData) || r.Header.Get("Content-Type") != "image/png" || r.Header.Get("X-SHA-256") != hash {
			t.Error("invalid image body")
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "Nostr "))
		var auth nostr.Event
		if err != nil || json.Unmarshal(raw, &auth) != nil || auth.Kind != 24242 || auth.PubKey.Hex() != pubkey || !auth.CheckID() || !auth.VerifySignature() || auth.Tags.FindWithValue("server", "127.0.0.1") == nil || auth.Tags.FindWithValue("x", hash) == nil || auth.Tags.FindWithValue("t", "upload") == nil || auth.Tags.Find("expiration") == nil {
			t.Error("invalid Blossom authorization")
		}
		json.NewEncoder(w).Encode(map[string]string{"url": url, "sha256": hash})
	}))
	defer srv.Close()
	m.media.client = srv.Client()
	m.prefs.Blossom = srv.URL
	pressKey(m, 'c', 0)
	pressKey(m, 'u', tea.ModCtrl)
	m.Update(tea.PasteMsg{Content: path})
	m.Update(pressKey(m, tea.KeyEnter, 0)())
	if calls.Load() != 0 || len(m.draft.files) != 1 || !strings.Contains(m.View().Content, "two words.png") {
		t.Fatal("expected local attachment only")
	}
	m.publish = func(_ context.Context, _ httpx.Viewer, ev nostrx.Event, _ nostrx.AuthSigner) (nostrx.PublishResult, error) {
		if ev.Content != url || len(ev.Tags) != 1 || ev.Tags[0][0] != "imeta" || ev.Tags[0][4] != "dim 10x6" || nostrx.ValidateSignedEvent(ev) != nil {
			t.Fatal("wrong image-only note")
		}
		return nostrx.PublishResult{}, nil
	}
	for range 2 {
		m.Update(pressKey(m, 's', tea.ModCtrl)())
	}
	if calls.Load() != 1 || m.draft.files[0].uploaded != url {
		t.Fatal("lost successful upload on retry")
	}
	pressKey(m, 'x', tea.ModCtrl)
	if len(m.draft.files) > 0 || pressKey(m, 's', tea.ModCtrl) != nil {
		t.Fatal("removed attachment still in draft")
	}
}

func TestHighResolutionJPEGViewingOnly(t *testing.T) {
	// Adjust the frame header to check a real camera resolution without
	// allocating a 60-megapixel image in the test.
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	frame := bytes.Index(data, []byte{0xff, 0xc0})
	if frame < 0 {
		t.Fatal("missing JPEG frame header")
	}
	binary.BigEndian.PutUint16(data[frame+5:], 6328)
	binary.BigEndian.PutUint16(data[frame+7:], 9528)
	if cfg, _, err := checkedImage(data, true); err != nil || cfg.Width != 9528 || cfg.Height != 6328 {
		t.Fatalf("viewing high-resolution photo: %+v, %v", cfg, err)
	}
	if _, _, err := checkedImage(data, false); err == nil {
		t.Fatal("accepted oversized attachment")
	}
	binary.BigEndian.PutUint16(data[frame+5:], 8000)
	if _, _, err := checkedImage(data, true); err == nil {
		t.Fatal("accepted remote JPEG over 64 megapixels")
	}
}

func TestMediaSafety(t *testing.T) {
	if _, _, err := decodePicture([]byte("<svg></svg>")); err == nil {
		t.Fatal("accepted vector markup")
	}
	if _, err := imageBytes(io.LimitReader(zeroReader{}, imageLimit+1), imageLimit); err == nil {
		t.Fatal("oversized file")
	}
	for _, raw := range []string{"http://plain.example/", "https://user@host.test", "file:///foo", "https://example.org/#x"} {
		if validServer(raw) {
			t.Error("accepted", raw)
		}
	}
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		json.NewEncoder(w).Encode(map[string]string{"url": "https://example.org/file.png", "sha256": "mismatch"})
	}))
	defer srv.Close()
	if _, err := fetchPicture(t.Context(), mediaClient(), srv.URL+"/foo.png"); err == nil || requests.Load() != 0 {
		t.Fatal("private image host was contacted")
	}
	if _, err := upload(t.Context(), srv.Client(), srv.URL, &signingKey{nostr.Generate()}, attachment{data: pngBytes(t), hash: "expected"}); err == nil {
		t.Fatal("accepted mismatched hash")
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestImageMode(t *testing.T) {
	blob := pngBytes(t)
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		w.Write(blob)
	}))
	defer srv.Close()
	m := newModel(t.Context(), preferences{NPub: nostrx.EncodeNPub(testKey)}, nil, nil)
	m.media.client = srv.Client()
	ev := nostrx.Event{Kind: 1, PubKey: testKey, ID: strings.Repeat("1", 64), Content: srv.URL + "/a.png", Tags: [][]string{{"imeta", "url " + srv.URL + "/second", "m image/png"}}}
	it := timeline{}.note(ev)
	_, cmd := m.Update(loaded{doc: document{items: []item{it}}})
	if len(it.pictures) != 2 || cmd != nil || len(m.View().Images) > 0 {
		t.Fatal("images fetched by default")
	}
	load := pressKey(m, 'i', 0)
	if load == nil {
		t.Fatal("no visible image fetch")
	}
	batch, ok := load().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatal("expected both visible tiles to load")
	}
	for _, fetch := range batch {
		m.Update(fetch())
	}
	v := m.View()
	if len(v.Images) != 2 || v.Images[0].X+v.Images[0].Width >= v.Images[1].X || v.Images[0].Y < contentTop || v.Images[0].Clip.Max.Y != m.height-2 || v.Images[0].Image.Bounds().Dx() != 10 {
		t.Fatal("missing or unclipped preview")
	}
	pressKey(m, 'v', 0)
	if v := m.View(); len(v.Images) != 1 || v.Images[0].Height != m.height-2 || !strings.Contains(v.Content, "1/2") {
		t.Fatal("full screen image unavailable")
	}
	if pressKey(m, tea.KeyRight, 0) != nil {
		t.Fatal("already visible second tile fetched again")
	}
	if !strings.Contains(m.View().Content, "2/2") {
		t.Fatal("image paging failed")
	}
	pressKey(m, tea.KeyEscape, 0)
	pressKey(m, 'i', 0)
	if m.media.enabled || len(m.View().Images) != 0 {
		t.Fatal("images left behind")
	}
	if pressKey(m, 'i', 0) != nil || requests.Load() != 2 {
		t.Fatal("cached image fetched again")
	}
	pressKey(m, 'o', 0)
	pressKey(m, tea.KeyEnter, 0)
	if m.media.full == nil {
		t.Fatal("Enter on selected image did not open viewer")
	}
	// Verify actual renderer output without a physical Kitty terminal.
	var out bytes.Buffer
	program := tea.NewProgram(imageFrame{view: m.View()}, tea.WithInput(nil), tea.WithOutput(&out), tea.WithWindowSize(80, 24), tea.WithoutSignals(), tea.WithImageProtocol(tea.ImageProtocolKitty))
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b_G") || !strings.Contains(out.String(), "a=T") || !strings.Contains(out.String(), "iVBOR") {
		t.Fatal("Kitty transfer missing")
	}
}

type imageFrame struct{ view tea.View }

func (f imageFrame) Init() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return tea.Quit() })
}
func (f imageFrame) Update(tea.Msg) (tea.Model, tea.Cmd) { return f, nil }
func (f imageFrame) View() tea.View                      { return f.view }

// Answer Bubble Tea's real capability probe over a pipe, including the image
// ID the terminal was asked about. No running terminal or network is needed.
type ghosttyTerminal struct {
	input   *io.PipeWriter
	once    sync.Once
	capture bytes.Buffer
}

func (term *ghosttyTerminal) Write(b []byte) (int, error) {
	term.capture.Write(b)
	if i := bytes.Index(b, []byte("\x1b_G")); i >= 0 && bytes.Contains(b[i:], []byte("a=q")) {
		term.once.Do(func() {
			query := string(b[i:])
			_, rest, _ := strings.Cut(query, "i=")
			id := strings.Split(strings.Split(rest, ",")[0], ";")[0]
			io.WriteString(term.input, "\x1b_Gi="+id+";OK\x1b\\\x1bP>|ghostty 1.3.1\x1b\\\x1b[6;20;10t\x1b[?62;52c")
		})
	}
	return len(b), nil
}

type terminalProbe struct{ m *model }

func (p terminalProbe) Init() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tea.Quit() })
}
func (p terminalProbe) View() tea.View { return p.m.View() }
func (p terminalProbe) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if support, ok := msg.(tea.ImageSupportMsg); ok {
		p.m.Update(support)
		return p, tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return tea.Quit() })
	}
	return p, nil
}

func TestRexImageProtocol(t *testing.T) {
	for _, tt := range []struct {
		name, terminal, tmux, sty, setting string
		want                               tea.ImageProtocol
	}{
		{"default", "rex", "", "", "", tea.ImageProtocolKitty},
		{"auto", "Rex", "", "", "auto", tea.ImageProtocolKitty},
		{"explicit blocks", "rex", "", "", "blocks", tea.ImageProtocolHalfBlocks},
		{"tmux", "rex", "session", "", "auto", tea.ImageProtocolAuto},
		{"screen", "rex", "", "session", "", tea.ImageProtocolAuto},
		{"other terminal", "ghostty", "", "", "", tea.ImageProtocolAuto},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TERM_PROGRAM", tt.terminal)
			t.Setenv("TMUX", tt.tmux)
			t.Setenv("STY", tt.sty)
			got, err := (preferences{ImageProtocol: tt.setting}).protocol()
			if err != nil || got != tt.want {
				t.Fatalf("protocol() = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}

func TestGhosttyDetectionAndFallback(t *testing.T) {
	m := openSample(t, sampleDiscussion(t, 1, 0, 1))
	m.key("i")
	m.current.items[0].pictures = []string{"https://images.example/photo.jpg"}
	m.reflow()
	for _, slot := range m.media.slots {
		m.media.cache.Add(slot.raw, pictureResult{raw: slot.raw, pic: image.NewRGBA(image.Rect(0, 0, 16, 12))})
	}
	in, out := io.Pipe()
	defer in.Close()
	defer out.Close()
	term := &ghosttyTerminal{input: out}
	p := tea.NewProgram(terminalProbe{m}, tea.WithInput(in), tea.WithOutput(term), tea.WithEnvironment([]string{"TERM=xterm-ghostty", "TERM_PROGRAM=ghostty"}), tea.WithoutSignals(), tea.WithWindowSize(80, 44), tea.WithColorProfile(colorprofile.TrueColor))
	if _, err := p.Run(); err != nil {
		t.Fatal(err)
	}
	if m.media.support.Protocol != tea.ImageProtocolKitty || !strings.Contains(term.capture.String(), "a=T") {
		t.Fatalf("Ghostty renderer = %s, want native image data", m.media.support.Protocol)
	}
	m.Update(tea.ImageSupportMsg{Protocol: tea.ImageProtocolHalfBlocks, CellWidth: 10, CellHeight: 20})
	if len(m.View().Images) != 1 || !strings.Contains(m.View().Content, "[U]") {
		t.Fatal("fallback should keep photo and use legible initials")
	}
	if proto, err := (preferences{ImageProtocol: "kitty"}).protocol(); err != nil || proto != tea.ImageProtocolKitty {
		t.Fatal("Kitty override ignored")
	}
}
