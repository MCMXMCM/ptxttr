package main

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"unicode"

	"ptxt-nstr/internal/nostrx"
)

// Relay content is untrusted. Remove terminal controls and direction overrides
// before laying out text. Do not silently repair URLs containing them.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
}

func singleLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

var webLink = regexp.MustCompile("(?i)\\bhttps?://[^\\s<>\"'\x60]+")

func validLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		u.User == nil && !strings.ContainsAny(raw, "\\ \n") && raw == clean(raw)
}

func findLinks(text string) []string {
	var urls []string
	seen := map[string]bool{}
	for _, raw := range webLink.FindAllString(text, 100) {
		link := strings.TrimRight(raw, ".,;:!?]}")
		for strings.HasSuffix(link, ")") && strings.Count(link, ")") > strings.Count(link, "(") {
			link = strings.TrimSuffix(link, ")")
		}
		if validLink(link) && !seen[link] {
			urls = append(urls, link)
			seen[link] = true
		}
	}
	return urls
}

func eventLinks(e nostrx.Event) []string {
	parts := []string{e.Content}
	for _, tag := range e.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "imeta":
			for _, field := range tag[1:] {
				if raw, ok := strings.CutPrefix(field, "url "); ok {
					parts = append(parts, raw)
				}
			}
		case "image", "url", "r", "thumb":
			parts = append(parts, tag[1])
		}
	}
	return findLinks(strings.Join(parts, "\n"))
}

func openLink(ctx context.Context, raw string) error {
	if !validLink(raw) {
		return errors.New("Only HTTP and HTTPS links can be opened.")
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.CommandContext(ctx, opener, raw).Run()
}
