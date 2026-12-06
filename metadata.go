/*
   Copyright (c) 2026, Vitalii Tereshchuk / xVoLAnD (https://dotoca.net). All rights reserved.
   Homepage: https://dotoca.net/ytd
*/

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
)

// meta is the subset of yt-dlp's JSON metadata that the progress card needs.
type meta struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Channel    string  `json:"channel"`
	Uploader   string  `json:"uploader"`
	Duration   float64 `json:"duration"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	FPS        float64 `json:"fps"`
	Resolution string  `json:"resolution"`
	Thumbnail  string  `json:"thumbnail"`
	Thumbnails []struct {
		URL    string `json:"url"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	} `json:"thumbnails"`
	Ext     string `json:"ext"`
	Type    string `json:"_type"`
	Entries []meta `json:"entries"`
}

// parseMetadata decodes yt-dlp --dump-single-json output. Playlists expose an
// "entries" array; the first playable entry is used for the preview card.
func parseMetadata(data []byte) (meta, error) {
	var m meta
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("parse yt-dlp metadata: %w", err)
	}
	if m.Type == "playlist" && len(m.Entries) > 0 {
		m = m.Entries[0]
	}
	if m.Title == "" {
		m.Title = m.ID
	}
	return m, nil
}

// maxThumbnailCandidates bounds the number of HTTP attempts made for a preview.
// A card that never appears is worse than a card without an image.
const maxThumbnailCandidates = 8

// thumbnailURL picks the largest thumbnail advertised by yt-dlp. Some
// extractors only provide the single "thumbnail" field.
func (m meta) thumbnailURL() string {
	best := m.Thumbnail
	bestArea := 0
	for _, t := range m.Thumbnails {
		if t.URL == "" {
			continue
		}
		area := t.Width * t.Height
		if area > bestArea {
			best, bestArea = t.URL, area
		}
	}
	return best
}

// thumbnailCandidates lists thumbnail URLs in the order they should be tried.
// yt-dlp can advertise a thumbnail that no longer exists — for example a
// localized i.ytimg.com/vi_lc/... URL that returns 404 while the plain /vi/
// thumbnail for the same video is available. Stable URLs come first, followed
// by id-derived templates; localized URLs are tried last.
func (m meta) thumbnailCandidates() []string {
	out := make([]string, 0, maxThumbnailCandidates)
	seen := make(map[string]struct{}, maxThumbnailCandidates)
	add := func(raw string) {
		if len(out) >= maxThumbnailCandidates {
			return
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		if _, ok := seen[raw]; ok {
			return
		}
		seen[raw] = struct{}{}
		out = append(out, raw)
	}

	stable, localized := m.rankedThumbnails()
	for _, u := range stable {
		add(u)
	}
	// Localized ytimg URLs are the ones most likely to be stale. Try the
	// id-derived equivalents before falling back to them.
	primary, advertised := m.Thumbnail, m.thumbnailURL()
	if !isLocalizedThumbnail(primary) {
		add(primary)
	}
	if !isLocalizedThumbnail(advertised) {
		add(advertised)
	}
	for _, u := range youtubeThumbnailURLs(m) {
		add(u)
	}
	add(primary)
	add(advertised)
	for _, u := range localized {
		add(u)
	}
	return out
}

type thumbnailEntry struct {
	url    string
	area   int
	index  int
	stable bool
}

// rankedThumbnails sorts advertised thumbnails by decreasing size and splits
// them into stable and localized groups. Width/height are often missing from
// yt-dlp output, so ytimg filenames supply a size hint as a fallback.
func (m meta) rankedThumbnails() (stable, localized []string) {
	entries := make([]thumbnailEntry, 0, len(m.Thumbnails))
	for i, t := range m.Thumbnails {
		if strings.TrimSpace(t.URL) == "" {
			continue
		}
		area := t.Width * t.Height
		if hint := thumbnailAreaHint(t.URL); hint > area {
			area = hint
		}
		entries = append(entries, thumbnailEntry{
			url:    strings.TrimSpace(t.URL),
			area:   area,
			index:  i,
			stable: !isLocalizedThumbnail(t.URL),
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].area != entries[j].area {
			return entries[i].area > entries[j].area
		}
		return entries[i].index < entries[j].index
	})
	for _, e := range entries {
		if e.stable {
			stable = append(stable, e.url)
		} else {
			localized = append(localized, e.url)
		}
	}
	return stable, localized
}

func isLocalizedThumbnail(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.HasSuffix(u.Host, "ytimg.com") && strings.HasPrefix(u.Path, "/vi_lc/")
}

// thumbnailAreaHint maps a ytimg filename to its usual resolution. It lets
// hqdefault outrank mqdefault even when yt-dlp reports no dimensions at all.
func thumbnailAreaHint(raw string) int {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasSuffix(u.Host, "ytimg.com") {
		return 0
	}
	name := path.Base(u.Path)
	name = strings.TrimSuffix(name, path.Ext(name))
	switch name {
	case "maxresdefault":
		return 1280 * 720
	case "hq720":
		return 1280*720 - 1
	case "sddefault":
		return 640 * 480
	case "hqdefault", "0":
		return 480 * 360
	case "mqdefault":
		return 320 * 180
	case "default", "1", "2", "3":
		return 120 * 90
	default:
		return 0
	}
}

// youtubeThumbnailURLs reconstructs the standard YouTube thumbnails from the
// video id. They are only used when the metadata itself points at ytimg.com,
// so ids from other sites cannot turn into bogus YouTube requests.
func youtubeThumbnailURLs(m meta) []string {
	if len(m.ID) != 11 {
		return nil
	}
	for _, r := range m.ID {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_') {
			return nil
		}
	}

	fromYTImg := false
	advertised := []string{m.Thumbnail}
	for _, t := range m.Thumbnails {
		advertised = append(advertised, t.URL)
	}
	for _, raw := range advertised {
		u, err := url.Parse(raw)
		if err == nil && strings.HasSuffix(u.Host, "ytimg.com") {
			fromYTImg = true
			break
		}
	}
	if !fromYTImg {
		return nil
	}

	const base = "https://i.ytimg.com/"
	return []string{
		base + "vi/" + m.ID + "/maxresdefault.jpg",
		base + "vi_webp/" + m.ID + "/maxresdefault.webp",
		base + "vi/" + m.ID + "/hqdefault.jpg",
		base + "vi/" + m.ID + "/sddefault.jpg",
		base + "vi/" + m.ID + "/0.jpg",
	}
}

// formatLabel returns a short quality label for the card, e.g. "1080p60".
// yt-dlp usually reports resolution as "3840x2160", which is shortened to the
// height-based form used by video players.
func (m meta) formatLabel() string {
	if m.Resolution != "" {
		parts := strings.Split(m.Resolution, "x")
		if len(parts) == 2 {
			if h, err := strconv.Atoi(parts[1]); err == nil && h > 0 {
				return heightLabel(h, m.FPS)
			}
		}
		return m.Resolution
	}
	if m.Height <= 0 {
		return ""
	}
	return heightLabel(m.Height, m.FPS)
}

func heightLabel(height int, fps float64) string {
	label := fmt.Sprintf("%dp", height)
	if fps >= 50 {
		label += strconv.Itoa(int(math.Round(fps)))
	}
	return label
}

// sourceLabel builds the "YouTube · Blender · 1080p60" style subtitle.
func (m meta) sourceLabel() string {
	parts := make([]string, 0, 4)
	if m.Channel != "" {
		parts = append(parts, m.Channel)
	} else if m.Uploader != "" {
		parts = append(parts, m.Uploader)
	}
	if label := m.formatLabel(); label != "" {
		parts = append(parts, label)
	}
	return strings.Join(parts, " · ")
}

// formatDuration renders seconds as m:ss or h:mm:ss.
func formatDuration(seconds float64) string {
	if seconds <= 0 {
		return ""
	}
	total := int(math.Round(seconds))
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}
