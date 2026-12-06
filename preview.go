/*
   Copyright (c) 2026, Vitalii Tereshchuk / xVoLAnD (https://dotoca.net). All rights reserved.
   Homepage: https://dotoca.net/ytd
*/

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/disintegration/imaging"
)

const previewBudget = 8 * time.Second

var previewClient = &http.Client{Timeout: 4 * time.Second}

// loadPreview downloads a usable thumbnail for the video. yt-dlp metadata can
// advertise a URL that no longer exists, so candidates are tried in order until
// one downloads and decodes. The whole chain shares a deadline: a slow host
// must not delay the progress card indefinitely.
func loadPreview(ctx context.Context, m meta) (image.Image, error) {
	urls := m.thumbnailCandidates()
	if len(urls) == 0 {
		return nil, fmt.Errorf("no thumbnail URL in metadata")
	}

	ctx, cancel := context.WithTimeout(ctx, previewBudget)
	defer cancel()

	failures := make([]string, 0, len(urls))
	for _, u := range urls {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("thumbnail search stopped: %w", err)
		}
		img, err := fetchThumbnail(ctx, u)
		if err == nil {
			return img, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", u, err))
	}
	return nil, fmt.Errorf("no usable thumbnail (%d tried): %s",
		len(failures), strings.Join(failures, "; "))
}

// fetchThumbnail downloads and decodes one candidate URL.
func fetchThumbnail(ctx context.Context, url string) (image.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("thumbnail request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; ytd/1.0)")
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/*;q=0.8")

	resp, err := previewClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download thumbnail: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download thumbnail: HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("read thumbnail: %w", err)
	}
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("decode thumbnail: %w", err)
	}
	return img, nil
}
