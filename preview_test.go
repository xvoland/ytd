/*
   Copyright (c) 2026, Vitalii Tereshchuk / xVoLAnD (https://dotoca.net). All rights reserved.
   Homepage: https://dotoca.net/ytd
*/

package main

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThumbnailCandidatesPrefersStableURLs(t *testing.T) {
	m, err := parseMetadata([]byte(`{
		"id": "mV2CyaFbVIQ",
		"thumbnail": "https://i.ytimg.com/vi_lc/mV2CyaFbVIQ/maxresdefault_en.jpg",
		"thumbnails": [
			{"url": "https://i.ytimg.com/vi_lc/mV2CyaFbVIQ/maxresdefault_en.jpg", "width": 1920, "height": 1080},
			{"url": "https://i.ytimg.com/vi/mV2CyaFbVIQ/mqdefault.jpg"},
			{"url": "https://i.ytimg.com/vi/mV2CyaFbVIQ/maxresdefault.jpg", "width": 1280, "height": 720}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	got := m.thumbnailCandidates()
	wantFirst := "https://i.ytimg.com/vi/mV2CyaFbVIQ/maxresdefault.jpg"
	if len(got) == 0 || got[0] != wantFirst {
		t.Fatalf("first candidate = %q, want %q (all: %q)", firstOrEmpty(got), wantFirst, got)
	}
	if got[len(got)-1] != "https://i.ytimg.com/vi_lc/mV2CyaFbVIQ/maxresdefault_en.jpg" {
		t.Fatalf("localized candidate must be last, got %q", got[len(got)-1])
	}
	seen := make(map[string]bool, len(got))
	for _, u := range got {
		if seen[u] {
			t.Fatalf("duplicate candidate: %q", u)
		}
		seen[u] = true
	}
}

func TestThumbnailCandidatesAddsYouTubeTemplates(t *testing.T) {
	m, err := parseMetadata([]byte(`{
		"id": "mV2CyaFbVIQ",
		"thumbnail": "https://i.ytimg.com/vi_lc/mV2CyaFbVIQ/maxresdefault_en.jpg"
	}`))
	if err != nil {
		t.Fatal(err)
	}

	got := m.thumbnailCandidates()
	template := "https://i.ytimg.com/vi/mV2CyaFbVIQ/maxresdefault.jpg"
	localized := "https://i.ytimg.com/vi_lc/mV2CyaFbVIQ/maxresdefault_en.jpg"
	if !containsString(got, template) {
		t.Fatalf("missing id-derived candidate %q in %q", template, got)
	}
	if indexOf(got, template) > indexOf(got, localized) {
		t.Fatalf("template must precede the broken localized URL: %q", got)
	}
}

func TestThumbnailCandidatesSkipsTemplatesForOtherSites(t *testing.T) {
	m, err := parseMetadata([]byte(`{
		"id": "mV2CyaFbVIQ",
		"thumbnail": "https://example.com/poster.jpg"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range m.thumbnailCandidates() {
		if strings.Contains(u, "ytimg.com") {
			t.Fatalf("non-YouTube metadata produced a YouTube URL: %q", u)
		}
	}
}

func TestLoadPreviewFallsBackToUsableCandidate(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path == "/0" {
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 2, 1)))
	}))
	defer server.Close()

	data := []byte(fmt.Sprintf(`{
		"thumbnail": %q,
		"thumbnails": [
			{"url": %q},
			{"url": %q}
		]
	}`, server.URL+"/0", server.URL+"/0", server.URL+"/1"))
	m, err := parseMetadata(data)
	if err != nil {
		t.Fatal(err)
	}

	img, err := loadPreview(context.Background(), m)
	if err != nil {
		t.Fatalf("loadPreview: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 2 || b.Dy() != 1 {
		t.Fatalf("unexpected image size: %v", b)
	}
	if requests < 2 {
		t.Fatalf("expected a retry after the 404, got %d request(s)", requests)
	}
}

func TestLoadPreviewReportsAllFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer server.Close()

	m, err := parseMetadata([]byte(fmt.Sprintf(`{
		"thumbnail": %q,
		"thumbnails": [{"url": %q}]
	}`, server.URL+"/0", server.URL+"/1")))
	if err != nil {
		t.Fatal(err)
	}

	_, err = loadPreview(context.Background(), m)
	if err == nil {
		t.Fatal("expected an error when every candidate fails")
	}
	if !strings.Contains(err.Error(), "2 tried") ||
		!strings.Contains(err.Error(), "/0") || !strings.Contains(err.Error(), "/1") {
		t.Fatalf("error should list both attempts: %v", err)
	}
}

func firstOrEmpty(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func indexOf(values []string, want string) int {
	for i, v := range values {
		if v == want {
			return i
		}
	}
	return -1
}

func containsString(values []string, want string) bool {
	return indexOf(values, want) >= 0
}
