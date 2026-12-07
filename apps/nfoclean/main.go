// Command nfoclean finds and repairs the episode metadata in a media
// library: NFOs whose video is gone, and NFOs that lost their episode number
// (Issue #21).
//
// It reads the ytvault state file to know which files belong to a live
// episode, and never deletes anything: a file it judges useless is moved
// into a quarantine directory that mirrors the library's layout.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"ytvault/internal/models"
	"ytvault/internal/nfoclean"
)

func main() {
	root := flag.String("root", "", "media library to scan (the container's /downloads)")
	statePath := flag.String("state", "", "ytvault state file (the container's /data/state.json)")
	quarantine := flag.String("quarantine", "", "directory the unused files are moved into")
	apply := flag.Bool("apply", false, "move the files; without it nothing on disk changes")
	asJSON := flag.String("report-json", "", "write the report to this file as JSON")
	maxDepth := flag.Int("max-video-depth", 0, "how far below an NFO's directory a video may live (default 4)")
	flag.Parse()

	if *root == "" || *statePath == "" {
		fmt.Fprintln(os.Stderr, "nfoclean: --root and --state are required")
		flag.Usage()
		os.Exit(2)
	}
	if *quarantine == "" {
		*quarantine = filepath.Join(*root, ".ytvault-quarantine")
	}

	live, err := readLiveItems(*statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nfoclean: %v\n", err)
		os.Exit(1)
	}

	report, err := nfoclean.Run(nfoclean.Options{
		Root:          *root,
		QuarantineDir: *quarantine,
		Apply:         *apply,
		MaxVideoDepth: *maxDepth,
	}, live)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nfoclean: %v\n", err)
		os.Exit(1)
	}

	printReport(report, *quarantine, *apply)

	if *asJSON != "" {
		if err := writeJSON(*asJSON, report); err != nil {
			fmt.Fprintf(os.Stderr, "nfoclean: %v\n", err)
			os.Exit(1)
		}
	}
	if len(report.Errors) > 0 {
		os.Exit(1)
	}
}

// readLiveItems reads the media items from the state file. The file is
// opened read-only: this tool never writes the state.
func readLiveItems(path string) ([]nfoclean.LiveItem, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read state file: %w", err)
	}
	var state struct {
		MediaItems []models.MediaItem `json:"mediaItems"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parse state file: %w", err)
	}
	items := make([]nfoclean.LiveItem, 0, len(state.MediaItems))
	for _, it := range state.MediaItems {
		items = append(items, nfoclean.LiveItem{
			ID:            it.ID,
			VideoID:       it.VideoID,
			FilePath:      it.FilePath,
			NFOPath:       it.NFOPath,
			ThumbPath:     it.ThumbnailPath,
			SeasonNumber:  it.SeasonNumber,
			EpisodeNumber: it.EpisodeNumber,
			HasNumbers:    it.SeasonNumber > 0 || it.EpisodeNumber > 0 || it.SeasonKey != "",
		})
	}
	return items, nil
}

// printReport writes a summary a human can act on.
func printReport(report *nfoclean.Report, quarantine string, apply bool) {
	mode := "report only (nothing changed)"
	if apply {
		mode = "applied"
	}
	fmt.Printf("media root: %s\n", report.Root)
	fmt.Printf("mode:        %s\n", mode)
	fmt.Printf("scanned:     %d NFO files (%d episode, %d series/season level)\n",
		report.Scanned, report.EpisodeNFOs, report.NonEpisode)

	if len(report.Quarantined) > 0 {
		fmt.Printf("\nmoved out of the library: %d\n", len(report.Quarantined))
		for _, a := range report.Quarantined {
			fmt.Printf("  %s\n    %s\n", a.Path, a.Reason)
		}
		fmt.Printf("  -> %s\n", quarantine)
	}
	if len(report.Repaired) > 0 {
		fmt.Printf("\nepisode numbers restored: %d\n", len(report.Repaired))
		for _, a := range report.Repaired {
			fmt.Printf("  %s\n    %s\n", a.Path, a.Reason)
		}
	}
	if len(report.StateLive) > 0 {
		fmt.Printf("\nkept although no video was found (the state still points at them): %d\n", len(report.StateLive))
		for _, p := range report.StateLive {
			fmt.Printf("  %s\n", p)
		}
	}
	if len(report.Mismatched) > 0 {
		fmt.Printf("\nepisode number differs from the state: %d\n", len(report.Mismatched))
		for _, p := range report.Mismatched {
			fmt.Printf("  %s\n", p)
		}
	}
	if len(report.Unmanaged) > 0 {
		fmt.Printf("\nno episode number and not in the state (left alone): %d\n", len(report.Unmanaged))
		for i, p := range report.Unmanaged {
			if i == 20 {
				fmt.Printf("  ... and %d more\n", len(report.Unmanaged)-20)
				break
			}
			fmt.Printf("  %s\n", p)
		}
	}
	if len(report.Unreadable) > 0 {
		fmt.Printf("\ncould not be read (left alone): %d\n", len(report.Unreadable))
		for _, p := range report.Unreadable {
			fmt.Printf("  %s\n", p)
		}
	}
	if len(report.Errors) > 0 {
		fmt.Printf("\nfailed (the file was left where it is): %d\n", len(report.Errors))
		for _, e := range report.Errors {
			fmt.Printf("  %s\n", e)
		}
	}
}

// writeJSON writes the report as JSON, for a caller that reads it.
func writeJSON(path string, report *nfoclean.Report) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create report dir: %w", err)
		}
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}
