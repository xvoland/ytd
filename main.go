/*
   Copyright (c) 2026, Vitalii Tereshchuk / xVoLAnD (https://dotoca.net). All rights reserved.
   Homepage: https://dotoca.net/ytd
*/

// Command ytd is a terminal download wrapper around yt-dlp. It shows a preview
// of the video thumbnail which gains colour as the download progresses.
package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "golang.org/x/image/webp"
	_ "image/gif"
	_ "image/jpeg"
)

const defaultVersion = "x.x.x"

// Sentinel errors mapped to conventional Unix exit codes by main().
var (
	errUsage       = errors.New("usage error")
	errMissing     = errors.New("dependency not found")
	errInterrupted = errors.New("interrupted")
)

// version is injected at build time via -ldflags "-X main.version=...".
var version = defaultVersion

// buildSource is injected at build time and shown only for non-release builds.
var buildSource = "local"

type options struct {
	ytdlpBin    string
	mode        string
	imageWidth  int
	cellWidth   int
	cellHeight  int
	noPreview   bool
	debug       bool
	showHelp    bool
	showVersion bool
	passthrough []string
}

func main() {
	log.SetFlags(0)

	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ytd: %v\n", err)
		fmt.Fprintln(os.Stderr, "Try 'ytd --help' for more information.")
		os.Exit(2)
	}
	if opts.showHelp {
		printHelp()
		return
	}
	if opts.showVersion {
		printBanner()
		return
	}
	if err := run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "ytd: %v\n", err)
		switch {
		case errors.Is(err, errUsage):
			os.Exit(2) // invalid or missing arguments
		case errors.Is(err, errMissing):
			os.Exit(127) // required external command not found
		case errors.Is(err, errInterrupted):
			os.Exit(130) // 128 + SIGINT
		default:
			os.Exit(1)
		}
	}
}

// parseArgs separates ytd's own flags from the arguments that must be passed
// to yt-dlp. Everything that is not a ytd flag is forwarded verbatim, in the
// original order, so any yt-dlp option keeps working.
func parseArgs(args []string) (options, error) {
	o := options{
		ytdlpBin:   "yt-dlp",
		mode:       "auto",
		cellWidth:  defaultCellWidth,
		cellHeight: defaultCellHeight,
	}

	// Priority: explicit CLI flag > environment variable > default.
	if v := os.Getenv("YTD_YTDLP"); v != "" {
		o.ytdlpBin = v
	}
	if v := os.Getenv("YTD_MODE"); v != "" {
		o.mode = v
	}
	if v := os.Getenv("YTD_WIDTH"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			o.imageWidth = n
		}
	}
	if v := os.Getenv("YTD_CELL_WIDTH"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			o.cellWidth = n
		}
	}
	if v := os.Getenv("YTD_CELL_HEIGHT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			o.cellHeight = n
		}
	}

	passthrough := make([]string, 0, len(args))

	valueFlags := map[string]func(string) error{
		"--ytdlp": func(v string) error { o.ytdlpBin = v; return nil },
		"--mode":  func(v string) error { o.mode = v; return nil },
		"--width": func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("invalid --width %q: expected a number", v)
			}
			o.imageWidth = n
			return nil
		},
		"--cell-width": func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid --cell-width %q: expected a positive number", v)
			}
			o.cellWidth = n
			return nil
		},
		"--cell-height": func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid --cell-height %q: expected a positive number", v)
			}
			o.cellHeight = n
			return nil
		},
	}

	for i := 0; i < len(args); i++ {
		a := args[i]

		switch a {
		case "--":
			passthrough = append(passthrough, args[i+1:]...)
			i = len(args)
			continue
		case "--help", "-h":
			o.showHelp = true
			continue
		case "--version", "-V":
			o.showVersion = true
			continue
		case "--no-preview":
			o.noPreview = true
			continue
		case "--debug":
			o.debug = true
			continue
		}

		handled := false
		for name, setter := range valueFlags {
			if a == name {
				if i+1 >= len(args) {
					return o, fmt.Errorf("%s requires a value", name)
				}
				i++
				if err := setter(args[i]); err != nil {
					return o, err
				}
				handled = true
				break
			}
			if strings.HasPrefix(a, name+"=") {
				if err := setter(strings.TrimPrefix(a, name+"=")); err != nil {
					return o, err
				}
				handled = true
				break
			}
		}
		if handled {
			continue
		}

		passthrough = append(passthrough, a)
	}

	o.passthrough = passthrough
	return o, nil
}

// printDiagnostics writes lines to stderr with an explicit carriage return.
// This keeps output aligned even if the terminal has not been fully restored
// from raw mode yet.
func printDiagnostics(lines []string) {
	if len(lines) == 0 {
		return
	}
	var b strings.Builder
	for _, line := range lines {
		b.WriteString("\r")
		b.WriteString(strings.TrimRight(line, "\r"))
		b.WriteString("\r\n")
	}
	fmt.Fprint(os.Stderr, b.String())
}

func run(o options) error {
	if len(o.passthrough) == 0 {
		// Running without arguments shows the version and copyright banner,
		// like other tools by the same author.
		printBanner()
		fmt.Println()
		return fmt.Errorf("%w: no URL given (see 'ytd --help')", errUsage)
	}
	if _, err := exec.LookPath(o.ytdlpBin); err != nil {
		return fmt.Errorf("%w: %s not found in PATH: %v", errMissing, o.ytdlpBin, err)
	}

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()

	started := time.Now()

	// Terminal probing can take up to 400 ms; overlap it with yt-dlp's
	// extraction instead of adding it to the time before the card appears.
	modeCh := make(chan displayMode, 1)
	go func() { modeCh <- detectDisplayMode(o.mode) }()

	var (
		m            meta
		card         *card
		tracker      progressTracker
		lastDraw     time.Time
		lastPct      = -1.0
		lastProgress progress
		drawErr      error
		logLines     []string
		stopKeys     func()
		stopOnce     sync.Once
	)
	stopInput := func() {
		stopOnce.Do(func() {
			if stopKeys != nil {
				stopKeys()
			}
		})
	}
	defer stopInput()

	// yt-dlp prints the metadata in the same process, just before its first
	// progress line. Setting up the card here avoids a second extraction and
	// puts the preview on screen while the transfer starts.
	onMeta := func(info meta) error {
		m = info
		mode := <-modeCh

		var base image.Image
		if !o.noPreview {
			previewErr := error(nil)
			base, previewErr = loadPreview(ctx, info)
			if previewErr != nil && o.debug {
				log.Printf("preview: %v", previewErr)
			}
		}

		card = newCard(os.Stdout, base, cardConfig{
			mode:       mode,
			imageWidth: o.imageWidth,
			cellWidth:  o.cellWidth,
			cellHeight: o.cellHeight,
			info:       info,
		})
		if err := card.start(); err != nil {
			return err
		}

		// ESC aborts the download just like Ctrl+C. Started after terminal
		// probing so both readers never contend for the same tty.
		stopKeys = watchCancel(ctx, cancel)

		// Paint the initial 0% frame at once: the image and text are visible
		// before yt-dlp reports its first real progress tick.
		return card.update(progress{}, info)
	}

	onProgress := func(sp streamProgress) {
		if card == nil {
			return
		}
		p := tracker.update(sp)
		lastProgress = p
		if drawErr != nil {
			return
		}
		now := time.Now()
		pctChanged := p.Percent-lastPct >= 0.5 || p.Percent < lastPct
		timePassed := now.Sub(lastDraw) >= 120*time.Millisecond
		finished := p.Status == statusFinished || p.Percent >= 100
		if !(pctChanged || timePassed) && !finished {
			return
		}
		lastPct, lastDraw = p.Percent, now
		drawErr = card.update(p, m)
	}

	result, err := download(ctx, o.ytdlpBin, o.passthrough, onMeta, onProgress, &logLines, o.debug)
	if err != nil && shouldRetry403(logLines, o.passthrough) {
		// YouTube can reject a CDN URL once and accept it on the next attempt.
		// The card is already on screen, so retry without re-printing metadata.
		tracker = progressTracker{}
		lastPct, lastDraw, lastProgress, drawErr = -1, time.Time{}, progress{}, nil
		printDiagnostics([]string{"ytd: YouTube returned 403; retrying with the web player client..."})
		retryArgs := append(append([]string(nil), o.passthrough...),
			"--extractor-args", "youtube:player_client=web")
		retryLogs := make([]string, 0)
		result, err = download(ctx, o.ytdlpBin, retryArgs, nil, onProgress, &retryLogs, o.debug)
		logLines = append(logLines, retryLogs...)
	}
	if err != nil {
		// Check before stopInput(): its cleanup cancels the context itself.
		interrupted := ctx.Err() != nil
		stopInput() // restore the terminal before writing any diagnostics
		reason := "Download failed"
		if interrupted {
			reason = "Cancelled by user"
			err = errInterrupted
		}
		if card != nil {
			_ = card.abortWith(reason)
		}
		printDiagnostics(tailLines(logLines, 8))
		if strings.Contains(strings.Join(logLines, "\n"), "HTTP Error 403") {
			printDiagnostics([]string{"Hint: YouTube can require cookies: --cookies-from-browser <browser>"})
		}
		return err
	}

	if card == nil {
		// No metadata line arrived; fall back to a plain summary.
		fmt.Printf("Downloaded: %s\n", finalNameOr(result, m))
		return nil
	}

	// Always paint a final, fully saturated frame before the summary.
	if lastProgress.Percent < 100 {
		lastProgress.Percent = 100
		lastProgress.Status = statusFinished
		_ = card.update(lastProgress, m)
	}

	finalName := result.Filename
	if finalName == "" {
		finalName = suggestedFilename(m)
	}
	_ = card.close(finalName)

	if len(logLines) > 0 && o.debug {
		fmt.Println(strings.Join(logLines, "\n"))
	}
	if o.debug {
		log.Printf("finished in %s", time.Since(started).Round(time.Millisecond))
	}
	return nil
}

func finalNameOr(result downloadResult, m meta) string {
	if result.Filename != "" {
		return result.Filename
	}
	return suggestedFilename(m)
}

// suggestedFilename builds a readable fallback name when yt-dlp did not report
// the final path (for example for formats without a destination line).
func suggestedFilename(m meta) string {
	name := m.Title
	if name == "" {
		name = m.ID
	}
	if name == "" {
		return "video"
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.', r == ' ':
			return r
		default:
			return '_'
		}
	}, name)
	name = strings.TrimSpace(name)
	if len(name) > 80 {
		name = name[:80]
	}
	if m.Ext != "" {
		return name + "." + m.Ext
	}
	return name
}
