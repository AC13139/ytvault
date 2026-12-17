package worker

// Adaptive download interval (Issue #78).
//
// The fixed interval is a guess: the same exit can take twenty successful
// downloads before YouTube throttles it, or three. A sliding window of the
// recent download attempts says how the session is doing right now, and the
// interval stretches with the failure rate before the block arrives — the
// cooldown of a bot check or a rate limit already handles "it arrived"
// (Issue #76).
//
// The window lives in memory only: after a restart the worker starts with
// the configured interval and learns again.

import (
	"log"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

const (
	// adaptiveMinSamples is how many attempts the window holds before the
	// failure rate is trusted: a single failure should not stretch the
	// interval.
	adaptiveMinSamples = 5
	// The multipliers of the configured interval by failure rate
	// (Issue #78).
	adaptiveFactorTwo   = 2
	adaptiveFactorFour  = 4
	adaptiveRateLow     = 0.30
	adaptiveRateCaution = 0.05
)

// adaptiveCountedFailures are the failures that say the pace is the
// problem: a transfer that broke off, a download that stalled, a captcha.
//
// Everything else stays out of the window: a video that is gone, a format
// it does not have, a wrong login or an internal error of yt-dlp would
// fail at any pace, and the pauses of the session (rate limit, bot check,
// stale cookies) have their own mechanisms (Issue #78).
var adaptiveCountedFailures = map[string]bool{
	"network": true,
	"stalled": true,
	"captcha": true,
}

// recordDownloadOutcome adds the result of one download attempt to the
// sliding window.
func (w *Worker) recordDownloadOutcome(task models.Task, success bool, code string) {
	if task.Type != "download" || w.store == nil {
		return
	}
	if !success && !adaptiveCountedFailures[code] {
		return
	}
	window := w.store.GetConfig().AdaptiveWindowSize
	if window <= 0 {
		window = store.DefaultAdaptiveWindowSize
	}
	w.mu.Lock()
	w.recentAttempts = append(w.recentAttempts, success)
	if len(w.recentAttempts) > window {
		w.recentAttempts = w.recentAttempts[len(w.recentAttempts)-window:]
	}
	w.mu.Unlock()
}

// intervalFactor returns how many times the configured interval is used
// right now: 1 when failures are rare, 2 up to 30%, 4 above that.
//
// A factor change is logged once, so the stretch can be seen in the log
// without looking at every download (Issue #78).
func (w *Worker) intervalFactor() int {
	if w.store != nil {
		cfg := w.store.GetConfig()
		if cfg.AdaptiveInterval != nil && !*cfg.AdaptiveInterval {
			w.mu.Lock()
			w.lastIntervalFactor = 1
			w.mu.Unlock()
			return 1
		}
	}
	w.mu.Lock()
	samples := len(w.recentAttempts)
	fails := 0
	for _, ok := range w.recentAttempts {
		if !ok {
			fails++
		}
	}
	factor := 1
	rate := 0.0
	if samples >= adaptiveMinSamples {
		rate = float64(fails) / float64(samples)
		switch {
		case rate > adaptiveRateLow:
			factor = adaptiveFactorFour
		case rate >= adaptiveRateCaution:
			factor = adaptiveFactorTwo
		}
	}
	prev := w.lastIntervalFactor
	w.lastIntervalFactor = factor
	w.mu.Unlock()
	if prev != factor && !(prev == 0 && factor == 1) {
		log.Printf("worker: download interval x%d (failure rate %.0f%% over %d recent attempts)",
			factor, rate*100, samples)
	}
	return factor
}
