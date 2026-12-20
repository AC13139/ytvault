package api

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/ytdlp"
)

// unixOrZero returns the Unix timestamp of t, or 0 when t was never set.
// The UI sorts on these numbers, so an unset date has to land at one end
// of the order instead of in the middle.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// ── Badge / tag helpers ───────────────────────────────────────────────────────

func statusBadge(status string) string {
	return fmt.Sprintf(`<span class="badge badge-%s">%s</span>`,
		html.EscapeString(status), html.EscapeString(status))
}

func tag(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return fmt.Sprintf(`<span class="tag">%s</span>`, html.EscapeString(text))
}

// ── Date-filter helpers ───────────────────────────────────────────────────────

// dateAfterPresets lists the yt-dlp --dateafter presets shown in the UI.
var dateAfterPresets = []struct{ v, l string }{
	{"", "Lifetime"},
	{"now-1days", "Last day"},
	{"now-3days", "Last 3 days"},
	{"now-7days", "Last week"},
	{"now-14days", "Last 2 weeks"},
	{"now-30days", "Last 30 days"},
	{"now-90days", "Last 3 months"},
	{"now-365days", "Last year"},
	{"now-730days", "Last 2 years"},
}

func buildDateAfterOptions(selected string) string {
	var b strings.Builder
	for _, p := range dateAfterPresets {
		sel := ""
		if p.v == selected {
			sel = ` selected`
		}
		fmt.Fprintf(&b, `<option value="%s"%s>%s</option>`,
			html.EscapeString(p.v), sel, html.EscapeString(p.l))
	}
	return b.String()
}

// ── Schedule cell (channel/playlist only) ────────────────────────────────────

func buildIntervalOptions(selected int) string {
	opts := []struct {
		v int
		l string
	}{
		{1, "1h"}, {6, "6h"}, {12, "12h"}, {24, "24h"}, {168, "1 week"},
	}
	var b strings.Builder
	for _, o := range opts {
		sel := ""
		if o.v == selected {
			sel = ` selected`
		}
		fmt.Fprintf(&b, `<option value="%d"%s>Every %s</option>`, o.v, sel, o.l)
	}
	return b.String()
}

func buildScheduleCell(sourceID string, kind models.SourceKind, schedBySource map[string]models.Schedule) string {
	// Schedules only make sense for channel/playlist (not a single video).
	if kind == models.SourceKindVideo {
		return `<span class="src-meta">N/A for videos</span>`
	}

	defaultInterval := 24
	autoDLChecked := ""
	defaultDateAfter := ""
	schedStatus := `<span class="src-meta">No schedule</span>`
	removeBtn := ""

	if sched, ok := schedBySource[sourceID]; ok {
		defaultInterval = sched.IntervalHours
		defaultDateAfter = sched.DateAfter
		if sched.AutoDownload {
			autoDLChecked = " checked"
		}
		state := "disabled"
		if sched.Enabled {
			state = "enabled"
		}
		autoLabel := ""
		if sched.AutoDownload {
			autoLabel = " + auto-dl"
		}
		nextRun := sched.NextRunAt.UTC().Format("2006-01-02 15:04 UTC")
		schedStatus = fmt.Sprintf(
			`<span class="src-meta">Every %dh%s · %s · next %s</span>`,
			sched.IntervalHours, autoLabel, statusBadge(state), nextRun,
		)
		removeBtn = fmt.Sprintf(
			` <button class="btn-sm btn-orange" onclick="removeSchedule(this,'%s')">Remove</button>`,
			html.EscapeString(sourceID),
		)
	}

	sid := html.EscapeString(sourceID)
	return fmt.Sprintf(
		`<div>%s</div>`+
			`<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap;margin-top:6px">`+
			`<select id="sched-interval-%s" style="width:auto;padding:4px 8px;font-size:12px">%s</select>`+
			`<select id="sched-dateafter-%s" style="width:auto;padding:4px 8px;font-size:12px">%s</select>`+
			`<label style="display:flex;align-items:center;gap:4px;font-size:12px;color:var(--text-secondary);cursor:pointer">`+
			`<input type="checkbox" id="sched-autodl-%s"%s style="width:auto;margin:0"> Auto-dl</label>`+
			`<button class="btn-sm btn-blue" onclick="setSchedule('%s')">Set</button>%s`+
			`</div>`,
		schedStatus,
		sid, buildIntervalOptions(defaultInterval),
		sid, buildDateAfterOptions(defaultDateAfter),
		sid, autoDLChecked,
		sid, removeBtn,
	)
}

// ── Actions cell ──────────────────────────────────────────────────────────────

var retentionOptions = []struct {
	v int
	l string
}{
	{0, "Default"},
	{30, "30 days"},
	{60, "60 days"},
	{90, "90 days"},
	{180, "180 days"},
	{365, "1 year"},
	{-1, "Keep forever"},
}

func buildRetentionSelect(sourceID string, current int) string {
	sid := html.EscapeString(sourceID)
	var b strings.Builder
	fmt.Fprintf(&b, `<select id="ret-%s" style="width:auto;padding:3px;font-size:11px" onchange="setRetention('%s',this.value)">`, sid, sid)
	for _, o := range retentionOptions {
		sel := ""
		if o.v == current {
			sel = ` selected`
		}
		fmt.Fprintf(&b, `<option value="%d"%s>%s</option>`, o.v, sel, html.EscapeString(o.l))
	}
	b.WriteString(`</select>`)
	return b.String()
}

func buildActionsCell(sourceID string, kind models.SourceKind, hasSchedule bool, retentionDays int, dateAfter string) string {
	sid := html.EscapeString(sourceID)
	posterBtn := fmt.Sprintf(
		` <button class="btn-sm btn-gray" title="Fetch or change poster image" onclick="withLoading(this,()=>fetchPoster('%s'))">Poster</button>`,
		sid,
	)
	if kind == models.SourceKindVideo {
		return fmt.Sprintf(
			`<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap">`+
				`<button class="btn-sm btn-gray" title="Re-scan this video" onclick="withLoading(this,()=>reindexSource('%s',''))">Reindex</button>`+
				`%s`+
				` <button class="btn-sm btn-orange" title="Remove this source and its media" onclick="deleteSource(this,'%s')">Remove</button>`+
				`</div>`,
			sid, posterBtn, sid,
		)
	}
	seriesBtn := fmt.Sprintf(
		` <button class="btn-sm btn-gray" title="Migrate existing downloads into the Series layout (moves files on disk; preview shown first)" onclick="reorganizeSource('%s')">Series</button>`,
		sid,
	)
	if kind == models.SourceKindCollection {
		// Collections: no reindex, no schedule. Poster + retention + cleanup + remove.
		return fmt.Sprintf(
			`<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap">`+
				`%s`+
				`</div>`+
				`<div style="display:flex;gap:6px;align-items:center;margin-top:6px">`+
				`<span class="src-meta" style="font-size:11px">Retention:</span>`+
				`%s`+
				`<button class="btn-sm btn-gray" title="Delete old downloaded media based on retention" onclick="cleanupSource('%s')">Clean up</button>`+
				`%s`+
				` <button class="btn-sm btn-orange" title="Remove this collection and all its media" onclick="deleteSource(this,'%s')">Remove</button>`+
				`</div>`,
			posterBtn,
			buildRetentionSelect(sourceID, retentionDays),
			sid, seriesBtn, sid,
		)
	}
	schedBtn := ""
	if !hasSchedule {
		schedBtn = fmt.Sprintf(
			` <button class="btn-sm btn-green" title="Set up recurring scan every 24h" onclick="withLoading(this,()=>quickSchedule('%s'))">Schedule</button>`,
			sid,
		)
	}
	return fmt.Sprintf(
		`<div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap">`+
			`<span class="src-meta" style="font-size:11px">Scan:</span>`+
			`<select id="scan-date-%s" style="width:auto;padding:3px 6px;font-size:11px" title="Date range for reindexing">%s</select>`+
			`<button class="btn-sm btn-gray" title="Scan for new videos" onclick="withLoading(this,()=>reindexSource('%s',document.getElementById('scan-date-%s').value))">Reindex</button>`+
			`%s`+
			`</div>`+
			`<div style="display:flex;gap:6px;align-items:center;margin-top:6px">`+
			`<span class="src-meta" style="font-size:11px">Retention:</span>`+
			`%s`+
			`<button class="btn-sm btn-gray" title="Delete old downloaded media based on retention" onclick="cleanupSource('%s')">Clean up</button>`+
			`%s`+
			`%s`+
			` <button class="btn-sm btn-orange" title="Remove this source and all its media" onclick="deleteSource(this,'%s')">Remove</button>`+
			`</div>`,
		sid, buildDateAfterOptions(dateAfter),
		sid, sid,
		schedBtn,
		buildRetentionSelect(sourceID, retentionDays),
		sid, posterBtn, seriesBtn, sid,
	)
}

// reorganizeResultShort renders the compact JSON task result as a short
// one-line summary for the Tasks table.
func reorganizeResultShort(result string) string {
	var s struct {
		DryRun     bool `json:"dryRun"`
		Migrated   int  `json:"migrated"`
		Skipped    int  `json:"skipped"`
		Failed     int  `json:"failed"`
		Renumbered int  `json:"renumbered"`
		Sources    int  `json:"sources"`
		Audit      *struct {
			DuplicateEpisodeNumbers int `json:"duplicateEpisodeNumbers"`
			MissingEpisodeNumbers   int `json:"missingEpisodeNumbers"`
			OrphanNFOs              int `json:"orphanNfos"`
			UnreadableNFOs          int `json:"unreadableNfos"`
		} `json:"audit"`
	}
	if err := json.Unmarshal([]byte(result), &s); err != nil {
		return "done"
	}
	label := "moved"
	if s.DryRun {
		label = "preview"
	}
	out := fmt.Sprintf("%s: %d %s · %d skipped · %d failed", label, s.Migrated, label, s.Skipped, s.Failed)
	// An episode that took another number is worth saying out loud: the
	// number it had is claimed by another file (Issue #21).
	if s.Renumbered > 0 {
		out += fmt.Sprintf(" · %d renumbered", s.Renumbered)
	}
	// The audit counts what a media server would still misread. Without them
	// the run looks clean while the library is not (Issue #21).
	if a := s.Audit; a != nil {
		if findings := a.DuplicateEpisodeNumbers + a.MissingEpisodeNumbers + a.OrphanNFOs + a.UnreadableNFOs; findings > 0 {
			out += fmt.Sprintf(" · %d duplicate numbers · %d without a number · %d orphan files",
				a.DuplicateEpisodeNumbers, a.MissingEpisodeNumbers, a.OrphanNFOs)
		}
	}
	return out
}

// ── Main handler ──────────────────────────────────────────────────────────────

func (a *App) cookieStatusForUI() (exists bool, sizeStr string, modTimeStr string, validStatus string, validClass string, hasLogin bool) {
	ex, size, modTime := a.cookiesFileInfo()
	if !ex {
		return false, "", "", "Missing", "badge-failed", false
	}
	sizeStr = fmt.Sprintf("%.1f KB", float64(size)/1024)
	modTimeStr = modTime.UTC().Format("2006-01-02 15:04 UTC")
	hasLogin = ytdlp.HasLoginCookies(a.cookiesPath)

	a.cookiesMu.Lock()
	v := a.cookiesValid
	failed := a.cookiesFailed
	a.cookiesMu.Unlock()

	if v == nil {
		// The worker checks the cookies on its own, and it finds out
		// earlier than a person clicking the button does (Issue #75).
		// The badge says the same thing the queue says (Issue #83).
		if valid, known, _ := a.worker.CookieStatus(); known {
			if valid {
				return true, sizeStr, modTimeStr, "Valid", "badge-succeeded", hasLogin
			}
			return true, sizeStr, modTimeStr, "Expired / Invalid", "badge-failed", hasLogin
		}
		if failed || a.worker.CookieCheckError() != "" {
			// The check could not be made. That is not a verdict about
			// the cookies (Issue #91).
			return true, sizeStr, modTimeStr, "Check failed", "badge-pending", hasLogin
		}
		return true, sizeStr, modTimeStr, "Not tested", "badge-pending", hasLogin
	}
	if failed {
		// The last check could not be made: the cookies are neither
		// proven good nor proven bad (Issue #91).
		return true, sizeStr, modTimeStr, "Check failed", "badge-pending", hasLogin
	}
	if *v {
		return true, sizeStr, modTimeStr, "Valid", "badge-succeeded", hasLogin
	}
	return true, sizeStr, modTimeStr, "Expired / Invalid", "badge-failed", hasLogin
}

// cookieCheckNote says what the last check of the cookies found, for the
// cookie panel.
//
// A check that could not be made is said as such: it is not a verdict
// about the cookies, and the reason belongs to the user (Issue #91).
func (a *App) cookieCheckNote() string {
	if reason := a.worker.CookieCheckError(); reason != "" {
		return "最后一次检查没能完成：" + html.EscapeString(reason) +
			"（这不代表 cookies 失效；队列仍按上一次的结果走）"
	}
	if _, _, message := a.worker.CookieStatus(); message != "" {
		return html.EscapeString(message)
	}
	return ""
}

func (a *App) handleIndex(w http.ResponseWriter, _ *http.Request) {
	// Verify downloaded files still exist on disk
	a.store.VerifyMediaFiles()

	sources := a.store.ListSources()
	tasks := a.store.ListTasks()
	schedules := a.store.ListSchedules()

	// The queue countdown: how many downloads are waiting, how many are in
	// flight, and when the next queued download may start.
	var queuedDownloads, runningDownloads int
	for _, t := range tasks {
		if t.Type != "download" {
			continue
		}
		switch t.Status {
		case models.TaskStatusQueued:
			queuedDownloads++
		case models.TaskStatusRunning:
			runningDownloads++
		}
	}
	var nextStartUnix int64
	if next := a.worker.NextDownloadStart(); !next.IsZero() {
		nextStartUnix = next.Unix()
	}
	// The tasks the worker already picked up. They keep the queued status
	// while they wait for their turn, so they can be stopped but not
	// started again.
	dispatched := a.worker.DispatchedTasks()
	// A session that cannot be talked to right now is paused until it has
	// cooled down, and the reason is told (Issue #75, #76).
	var pausedUntilUnix int64
	pauseReason := ""
	if pause, paused := a.worker.Pause(); paused {
		pauseReason = string(pause.Reason)
		if !pause.Until.IsZero() {
			pausedUntilUnix = pause.Until.Unix()
		}
	}

	schedBySource := map[string]models.Schedule{}
	for _, s := range schedules {
		schedBySource[s.SourceID] = s
	}

	var allMedia []models.MediaItem
	for _, src := range sources {
		allMedia = append(allMedia, a.store.ListMediaItemsBySource(src.ID)...)
	}

	// ── Source rows ───────────────────────────────────────────────────────────
	var sourceRows []string
	for _, s := range sources {
		mediaItems := a.store.ListMediaItemsBySource(s.ID)
		mediaCount := len(mediaItems)
		doneCount := 0
		for _, m := range mediaItems {
			if m.Status == models.MediaItemStatusDone {
				doneCount++
			}
		}

		// Progress percentage
		pct := 0
		if mediaCount > 0 {
			pct = doneCount * 100 / mediaCount
		}

		kindClass := "tag-video"
		if s.Kind == models.SourceKindChannel {
			kindClass = "tag-channel"
		} else if s.Kind == models.SourceKindPlaylist {
			kindClass = "tag-playlist"
		} else if s.Kind == models.SourceKindCollection {
			kindClass = "tag-playlist" // reuse playlist color for collections
		}

		// Determine if source is active (any downloading media or running tasks)
		isActive := false
		for _, m := range mediaItems {
			if m.Status == models.MediaItemStatusDownloading {
				isActive = true
				break
			}
		}
		activeClass := ""
		if isActive {
			activeClass = " source-active"
		}

		// URL line: hide for collections (no YouTube URL)
		urlLine := fmt.Sprintf(
			`<a href="%s" target="_blank" class="source-url" title="%s">%s</a>`,
			html.EscapeString(s.URL), html.EscapeString(s.URL), html.EscapeString(s.URL),
		)
		if s.Kind == models.SourceKindCollection {
			urlLine = ""
		}

		sourceRows = append(sourceRows, fmt.Sprintf(
			`<div class="source-card%s" data-progress="%d" data-kind="%s" data-title="%s" data-created="%d">`+
				`<img class="source-poster" src="/api/v1/sources/%s/poster" onerror="this.style.display='none'" style="width:52px;height:52px;border-radius:50%%;object-fit:cover;flex-shrink:0">`+
				`<div style="flex:1;min-width:0">`+
				`<div class="source-header">`+
				`<div class="src-title" title="%s">%s <span class="tag %s" style="vertical-align:middle;margin-left:4px">%s</span></div>`+
				`<span class="source-count">%d indexed · %d downloaded</span>`+
				`<button class="btn-sm btn-blue" onclick="viewMedia('%s')" style="flex-shrink:0">View</button>`+
				`</div>`+
				`%s`+
				`<div class="source-progress%s"><div class="source-progress-fill" style="width:%d%%"></div></div>`+
				`<div class="card-actions">%s</div>`+
				`</div></div>`,
			activeClass, pct,
			html.EscapeString(string(s.Kind)), html.EscapeString(s.Title), unixOrZero(s.CreatedAt),
			html.EscapeString(s.ID),
			html.EscapeString(s.Title), html.EscapeString(s.Title),
			kindClass, html.EscapeString(string(s.Kind)),
			mediaCount, doneCount,
			html.EscapeString(s.ID),
			urlLine,
			func() string {
				if isActive {
					return " source-progress-active"
				}
				return ""
			}(), pct,
			buildActionsCell(s.ID, s.Kind,
				func() bool { _, ok := schedBySource[s.ID]; return ok }(),
				s.RetentionDays,
				func() string {
					if sc, ok := schedBySource[s.ID]; ok {
						return sc.DateAfter
					}
					return ""
				}(),
			),
		))
	}
	if len(sourceRows) == 0 {
		sourceRows = []string{`<div class="empty-state"><div class="empty-icon">&#128250;</div><div class="empty-text">No sources yet</div><div class="empty-sub">Click + New Source in the sidebar to get started</div></div>`}
	}

	// ── Media filter options ──────────────────────────────────────────────────
	var filterOpts []string
	for _, src := range sources {
		title := src.Title
		if title == "" {
			title = src.ID
		}
		filterOpts = append(filterOpts, fmt.Sprintf(
			`<option value="%s">%s</option>`,
			html.EscapeString(src.ID), html.EscapeString(title),
		))
	}
	mediaFilterOptions := strings.Join(filterOpts, "")

	// The latest failed download task per media item is the fallback for
	// older failed items whose ErrorMsg predates the field, and the newer
	// source when the stored media state has not caught up with the task.
	type failedTaskReason struct {
		at  time.Time
		msg string
	}
	latestFailedTask := map[string]failedTaskReason{}
	for _, t := range tasks {
		if t.Type != "download" || t.EntityType != "media" || t.Status != models.TaskStatusFailed {
			continue
		}
		at := t.UpdatedAt
		if at.IsZero() {
			at = t.CreatedAt
		}
		msg := strings.TrimSpace(t.ErrorMessage)
		if msg == "" {
			msg = strings.TrimSpace(t.ErrorCode)
		}
		if msg == "" {
			continue
		}
		if prev, ok := latestFailedTask[t.EntityID]; !ok || at.After(prev.at) {
			latestFailedTask[t.EntityID] = failedTaskReason{at: at, msg: msg}
		}
	}

	// ── Media rows ────────────────────────────────────────────────────────────
	var mediaRows []string
	for _, m := range allMedia {
		dur := "—"
		if m.Duration > 0 {
			h, min, sec := m.Duration/3600, (m.Duration%3600)/60, m.Duration%60
			if h > 0 {
				dur = fmt.Sprintf("%dh%dm%ds", h, min, sec)
			} else {
				dur = fmt.Sprintf("%dm%ds", min, sec)
			}
		}

		// Pin toggle + action buttons
		mid := html.EscapeString(m.ID)
		pinIcon := "☆"
		pinTitle := "Pin (protect from cleanup)"
		if m.Pinned {
			pinIcon = "★"
			pinTitle = "Unpin"
		}
		pinBtn := fmt.Sprintf(
			`<span style="cursor:pointer;font-size:16px;color:%s" title="%s" onclick="togglePin('%s',this)">%s</span> `,
			func() string {
				if m.Pinned {
					return "#fbbf24"
				}
				return "#4b5563"
			}(),
			pinTitle, mid, pinIcon,
		)
		action := pinBtn
		switch m.Status {
		case models.MediaItemStatusFailed:
			action += fmt.Sprintf(
				`<button class="btn-sm btn-blue" onclick="withLoading(this,()=>retryMedia('%s'))">Retry</button>`+
					` <button class="btn-sm btn-orange" onclick="dismissMedia(this,'%s')">Remove</button>`,
				mid, mid)
		case models.MediaItemStatusPending:
			action += fmt.Sprintf(
				`<button class="btn-sm btn-blue" onclick="withLoading(this,()=>downloadMedia('%s'))">Download</button>`+
					` <button class="btn-sm btn-orange" onclick="dismissMedia(this,'%s')">Remove</button>`, mid, mid)
		case models.MediaItemStatusDone:
			action += fmt.Sprintf(
				`<button class="btn-sm btn-orange" onclick="dismissMedia(this,'%s')">Remove</button>`, mid)
		case models.MediaItemStatusMissing:
			action += fmt.Sprintf(
				`<button class="btn-sm btn-blue" onclick="withLoading(this,()=>downloadMedia('%s'))">Re-download</button>`+
					` <button class="btn-sm btn-orange" onclick="dismissMedia(this,'%s')">Remove</button>`, mid, mid)
		}

		// Status icon for thumbnail overlay

		// Build metadata line: duration, file size, upload date, download date
		metaParts := []string{}
		if m.Channel != "" {
			metaParts = append(metaParts, m.Channel)
		}
		metaParts = append(metaParts, dur)
		if m.FileSize > 0 {
			if m.FileSize >= 1<<30 {
				metaParts = append(metaParts, fmt.Sprintf("%.1f GB", float64(m.FileSize)/float64(1<<30)))
			} else if m.FileSize >= 1<<20 {
				metaParts = append(metaParts, fmt.Sprintf("%.1f MB", float64(m.FileSize)/float64(1<<20)))
			} else {
				metaParts = append(metaParts, fmt.Sprintf("%.0f KB", float64(m.FileSize)/1024))
			}
		}
		if m.UploadDate != nil {
			metaParts = append(metaParts, "uploaded "+m.UploadDate.Format("2006-01-02"))
		}
		// The download time is the item's last update, the same stamp the
		// "downloaded" label below shows. Items that are not done have no
		// download time yet and sort to the end of that order.
		downloadedUnix := int64(0)
		if m.Status == models.MediaItemStatusDone {
			downloadedUnix = unixOrZero(m.UpdatedAt)
		}
		uploadedUnix := int64(0)
		if m.UploadDate != nil {
			uploadedUnix = unixOrZero(*m.UploadDate)
		}
		if m.Status == models.MediaItemStatusDone && !m.UpdatedAt.IsZero() {
			metaParts = append(metaParts, "downloaded "+m.UpdatedAt.Format("2006-01-02"))
		}
		metaLine := html.EscapeString(strings.Join(metaParts, " · "))

		// File path tooltip with copy-on-click
		filePathAttr := ""
		if m.FilePath != "" {
			filePathAttr = fmt.Sprintf(` data-filepath="%s" title="%s — click to copy path" onclick="copyPath(this)" style="cursor:pointer"`,
				html.EscapeString(m.FilePath), html.EscapeString(m.FilePath))
		}

		// Map status to thumb class for proximal awareness
		thumbClass := "thumb-" + string(m.Status)
		// Hover status text (hidden by default, shown on hover). A failed
		// item shows its latest failure reason beside the status instead.
		statusLine := ""
		if m.Status == models.MediaItemStatusFailed {
			reason := strings.TrimSpace(m.ErrorMsg)
			if task, ok := latestFailedTask[m.ID]; ok && (reason == "" || task.at.After(m.UpdatedAt)) {
				reason = task.msg
			}
			displayReason := strings.Join(strings.Fields(reason), " ")
			if r := []rune(displayReason); len(r) > 500 {
				displayReason = string(r[:499]) + "…"
			}
			label := "failed"
			if displayReason != "" {
				label += " · " + displayReason
			}
			statusLine = fmt.Sprintf(`<span class="media-failed-reason" title="%s">%s</span>`,
				html.EscapeString(label), html.EscapeString(label))
		} else if m.Status != models.MediaItemStatusDone {
			statusLine = fmt.Sprintf(`<span class="media-hover-status">%s</span>`, html.EscapeString(string(m.Status)))
		}

		mediaRows = append(mediaRows, fmt.Sprintf(
			`<div class="media-row" data-media-id="%s" data-source="%s" data-status="%s" data-title="%s" data-duration="%d" data-downloaded="%d" data-uploaded="%d">`+
				`<div class="thumb-wrap %s"><img src="https://img.youtube.com/vi/%s/mqdefault.jpg" loading="lazy" onerror="this.style.display='none'"><span class="sr-only">%s</span></div>`+
				`<div class="media-info"%s><span class="m-title" title="%s">%s</span><span class="m-sub">%s</span>%s</div>`+
				`<div class="row-actions">%s</div></div>`,
			mid, html.EscapeString(m.SourceID), html.EscapeString(string(m.Status)),
			html.EscapeString(m.Title), m.Duration, downloadedUnix, uploadedUnix,
			thumbClass, html.EscapeString(m.VideoID), html.EscapeString(string(m.Status)),
			filePathAttr, html.EscapeString(m.Title), html.EscapeString(m.Title),
			metaLine, statusLine,
			action,
		))
	}
	if len(mediaRows) == 0 {
		mediaRows = []string{`<div class="empty-state"><div class="empty-icon">&#9654;</div><div class="empty-text">No media yet</div><div class="empty-sub">Add a source from + New Source — videos will appear here after scanning</div></div>`}
	}

	// ── Task rows ─────────────────────────────────────────────────────────────
	// Build lookup maps for human-readable entity names
	sourceNames := map[string]string{}
	for _, src := range sources {
		sourceNames[src.ID] = src.Title
	}
	mediaNames := map[string]string{}
	for _, m := range allMedia {
		mediaNames[m.ID] = m.Title
	}

	var taskRows []string
	for _, t := range tasks {
		// Human-readable type label
		typeLabel := "Index"
		if t.Type == "download" {
			typeLabel = "Download"
		} else if t.Type == "reorganize" {
			typeLabel = "Reorganize"
		}

		// Resolve entity to human name
		entityName := t.EntityID
		if t.EntityType == "source" {
			if name, ok := sourceNames[t.EntityID]; ok && name != "" {
				entityName = name
			}
		} else if t.EntityType == "media" {
			if name, ok := mediaNames[t.EntityID]; ok && name != "" {
				entityName = name
			}
		}

		// Action buttons
		action := ""
		if t.Status == models.TaskStatusQueued && !dispatched[t.ID] {
			action = fmt.Sprintf(
				`<button class="btn-sm btn-blue" onclick="withLoading(this,()=>startTask('%s'))">Start</button>`,
				html.EscapeString(t.ID),
			)
		}
		if t.Status == models.TaskStatusQueued && dispatched[t.ID] {
			// The worker is already on it: the task waits for its turn,
			// and this is how the user calls it back.
			action = fmt.Sprintf(
				`<button class="btn-sm btn-orange" onclick="withLoading(this,()=>cancelTask('%s'))">Stop</button>`,
				html.EscapeString(t.ID),
			)
		}
		if t.Status == models.TaskStatusRunning {
			action = fmt.Sprintf(
				`<button class="btn-sm btn-orange" onclick="withLoading(this,()=>cancelTask('%s'))">Stop</button>`,
				html.EscapeString(t.ID),
			)
		}
		if t.Status == models.TaskStatusFailed {
			// A download that was cut off keeps the bytes it fetched:
			// it can be continued instead of fetched again (Issue #64).
			if a.worker.ResumeAvailable(t) {
				action += fmt.Sprintf(
					`<button class="btn-sm btn-green" onclick="withLoading(this,()=>resumeTask('%s'))">Resume</button> `,
					html.EscapeString(t.ID),
				)
			}
			action += fmt.Sprintf(
				`<button class="btn-sm btn-blue" onclick="withLoading(this,()=>retryTask('%s'))">Retry</button> `,
				html.EscapeString(t.ID),
			)
		}
		if t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed {
			action += fmt.Sprintf(
				`<button class="btn-sm btn-orange" onclick="dismissTask(this,'%s')">Remove</button>`,
				html.EscapeString(t.ID),
			)
		}

		statusCell := statusBadge(string(t.Status))
		if t.Status == models.TaskStatusFailed {
			errMsg := html.EscapeString(t.ErrorMessage)
			// A video that is gone and a session that was rate-limited are
			// not failures of the app: they are shown in the muted colour.
			detailStyle := "cursor:pointer;font-size:11px;color:var(--danger-text);text-decoration:underline dotted"
			switch t.ErrorCode {
			case "unavailable", "rate_limited":
				detailStyle = "cursor:pointer;font-size:11px;color:var(--text-secondary);text-decoration:underline dotted"
			}
			statusCell += fmt.Sprintf(
				` <span title="%s — click to copy" style="%s" onclick="copyText(this.title.split(' — ')[0])">details</span>`,
				errMsg,
				detailStyle,
			)
			// The code says what kind of failure it was, so the hint does
			// not have to be dug out of the message (Issue #6).
			switch t.ErrorCode {
			case "bot_check", "auth_required", "cookie_invalid":
				statusCell += ` <a href="#cookies" onclick="showTab('cookies')" style="color:#60a5fa;font-size:11px">→ Cookies</a>`
			case "age_gate":
				statusCell += ` <span class="src-meta" style="font-size:11px" title="Verify your age at myaccount.google.com/birthday, then re-export cookies">age-restricted</span>`
			case "rate_limited":
				statusCell += ` <span class="src-meta" style="font-size:11px" title="YouTube limited this session. The queue waits for it to cool down.">rate-limited</span>`
			case "unavailable":
				statusCell += ` <span class="src-meta" style="font-size:11px" title="The video is gone: private, deleted or members-only. There is nothing to retry.">unavailable</span>`
			case "stalled":
				hint := "no progress"
				if t.PartialBytes > 0 {
					hint = "no progress — Resume"
				}
				statusCell += fmt.Sprintf(` <span class="src-meta" style="font-size:11px" title="The download made no progress; retry it to try again.">%s</span>`, hint)
			case "no_formats":
				statusCell += ` <span class="src-meta" style="font-size:11px" title="The session got no usable format list (only storyboards or none). Usually the session or the exit was throttled; try again later.">no usable formats</span>`
			}
		}
		// A task that waits for a session that has cooled down is not
		// failed: it is queued, and it says when it is tried again
		// (Issue #75, #76).
		if t.Status == models.TaskStatusQueued && t.DeferReason != "" {
			short := "等待队列恢复"
			switch t.DeferReason {
			case "cookie_invalid":
				// Only a new export of the cookies ends this wait.
				short = "等待 cookies"
			default:
				if t.RetryAfter != nil {
					short = fmt.Sprintf("将在 %s 重试", t.RetryAfter.UTC().Format("15:04"))
				}
			}
			statusCell += fmt.Sprintf(
				` <span class="src-meta" style="font-size:11px;color:var(--text-secondary)" title="%s">%s</span>`,
				html.EscapeString(t.ErrorMessage),
				html.EscapeString(short),
			)
		}
		createdAt := t.CreatedAt.UTC().Format("2006-01-02 15:04")
		// The updated column is the moment the status last changed. A task
		// stored before the field existed has no stamp, and says so.
		updatedAt := "—"
		updatedUnix := int64(0)
		if !t.UpdatedAt.IsZero() {
			updatedAt = t.UpdatedAt.UTC().Format("2006-01-02 15:04")
			updatedUnix = t.UpdatedAt.Unix()
		}
		resultCell := ""
		if t.Result != "" {
			summary := html.EscapeString(reorganizeResultShort(t.Result))
			resultCell = fmt.Sprintf(
				` <span class="src-meta" title="%s" style="cursor:help;font-size:11px;color:var(--text-secondary)">%s</span>`,
				html.EscapeString(t.Result), summary,
			)
		}
		taskRows = append(taskRows, fmt.Sprintf(
			`<tr data-task-id="%s" data-status="%s" data-title="%s" data-created="%d" data-updated="%d"><td>%s</td><td title="%s">%s</td><td>%s</td><td class="src-meta">%s%s</td><td class="src-meta">%s</td><td class="row-actions">%s</td></tr>`,
			html.EscapeString(t.ID), html.EscapeString(string(t.Status)),
			html.EscapeString(entityName),
			t.CreatedAt.Unix(), updatedUnix,
			html.EscapeString(typeLabel),
			html.EscapeString(entityName), html.EscapeString(entityName),
			statusCell,
			createdAt,
			resultCell,
			updatedAt,
			action,
		))
	}
	if len(taskRows) == 0 {
		taskRows = []string{`<tr><td colspan="6"><div class="empty-state"><div class="empty-icon">&#9889;</div><div class="empty-text">All systems go</div><div class="empty-sub">No active tasks</div></div></td></tr>`}
	}

	// ── Schedule rows ─────────────────────────────────────────────────────────
	var schedRows []string
	for _, sched := range schedules {
		src, _ := a.store.GetSource(sched.SourceID)
		srcTitle := src.Title
		if srcTitle == "" {
			srcTitle = sched.SourceID
		}
		state := statusBadge("disabled")
		if sched.Enabled {
			state = statusBadge("enabled")
		}
		dateLabel := "all time"
		if sched.DateAfter != "" {
			// Map the raw yt-dlp value to a human label
			for _, p := range dateAfterPresets {
				if p.v == sched.DateAfter {
					dateLabel = p.l
					break
				}
			}
			if dateLabel == "all time" {
				dateLabel = sched.DateAfter
			}
		}
		lastRun := "never"
		if sched.LastRunAt != nil {
			lastRun = sched.LastRunAt.UTC().Format("2006-01-02 15:04")
		}
		nextRun := sched.NextRunAt.UTC().Format("2006-01-02 15:04")
		sid := html.EscapeString(sched.SourceID)
		enableLabel := "Pause"
		enableClass := "btn-gray"
		if !sched.Enabled {
			enableLabel = "Start"
			enableClass = "btn-green"
		}
		autoDLChecked := ""
		if sched.AutoDownload {
			autoDLChecked = " checked"
		}
		actions := fmt.Sprintf(
			`<div style="display:flex;gap:4px;flex-wrap:wrap">`+
				`<button class="btn-sm %s" onclick="withLoading(this,()=>toggleSchedule('%s',%v))">%s</button>`+
				` <button class="btn-sm btn-orange" onclick="removeSchedule(this,'%s')">Remove</button>`+
				`</div>`,
			enableClass, sid, !sched.Enabled, enableLabel,
			sid,
		)
		schedRows = append(schedRows, fmt.Sprintf(
			`<tr><td title="%s">%s</td>`+
				`<td><select id="sched-iv-%s" style="width:auto;padding:3px;font-size:12px" onchange="autoSaveSchedule('%s')">%s</select></td>`+
				`<td><select id="sched-da-%s" style="width:auto;padding:3px;font-size:12px" onchange="autoSaveSchedule('%s')">%s</select></td>`+
				`<td><input type="checkbox" id="sched-ad-%s"%s style="width:auto;margin:0" onchange="autoSaveSchedule('%s')"></td>`+
				`<td>%s</td><td class="src-meta">%s</td><td class="src-meta">%s</td><td>%s</td></tr>`,
			html.EscapeString(srcTitle), html.EscapeString(srcTitle),
			sid, sid, buildIntervalOptions(sched.IntervalHours),
			sid, sid, buildDateAfterOptions(sched.DateAfter),
			sid, autoDLChecked, sid,
			state, lastRun, nextRun, actions,
		))
	}
	if len(schedRows) == 0 {
		schedRows = []string{`<tr><td colspan="8" class="empty">No schedules — use the "Schedule" button on a channel or playlist source</td></tr>`}
	}

	// Check if any task is running (for auto-refresh)
	hasRunning := false
	for _, t := range tasks {
		if t.Status == models.TaskStatusRunning {
			hasRunning = true
			break
		}
	}
	// Ambient health poll — always on, updates CSS states only, no page flash
	autoRefreshJS := `(function ambientPoll(){
  let prevActive=` + fmt.Sprintf("%v", hasRunning) + `;
  function poll(){
    const tab=location.hash.slice(1);
    if(tab==='settings'||tab==='cookies'||tab==='new')return setTimeout(poll,8000);
    refreshTaskQueue();
    fetch('/api/v1/health-summary').then(r=>r.json()).then(d=>{
      const m=d.media||{};const t=d.tasks||{};
      const hasActive=(t.running||0)>0||(t.queued||0)>0||(m.downloading||0)>0;
      const hasFailed=(t.failed||0)>0||(m.failed||0)>0;
      // Update activity river
      const river=document.getElementById('activity-river');
      if(river){
        if(hasActive&&hasFailed)river.className='activity-river flowing has-errors';
        else if(hasActive)river.className='activity-river flowing'+((t.running||0)>2?' flowing-fast':'');
        else if(hasFailed)river.className='activity-river has-errors';
        else river.className='activity-river idle';
      }
      // Update nav pulses
      const mp=document.getElementById('nav-media-pulse');
      if(mp){if((m.downloading||0)>0)mp.className='nav-pulse active';else if((m.failed||0)>0)mp.className='nav-pulse attention';else mp.className='nav-pulse settled';}
      const tp=document.getElementById('nav-tasks-pulse');
      const taskActive=(t.running||0)>0||(t.queued||0)>0;
      const taskFailed=(t.failed||0)>0;
      if(tp){if(taskActive)tp.className='nav-pulse active';else if(taskFailed)tp.className='nav-pulse attention';else tp.className='nav-pulse settled';}
      // Update source card breathing — only when media is downloading
      const mediaActive=(m.downloading||0)>0;
      document.querySelectorAll('.source-card').forEach(c=>{if(mediaActive)c.classList.add('source-active');else c.classList.remove('source-active');});
      // Reload only when transitioning from active to idle (work finished)
      if(prevActive&&!hasActive){prevActive=false;setTimeout(()=>location.reload(),1500);return;}
      prevActive=hasActive;
      setTimeout(poll,hasActive?5000:15000);
    }).catch(()=>setTimeout(poll,10000));
  }
  setTimeout(poll,3000);
})();`

	// ── Page template ─────────────────────────────────────────────────────────
	page := `<!doctype html><html lang="en" data-theme="dark">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>YtVault</title>
<link rel="preconnect" href="https://fonts.googleapis.com"><link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Roboto:wght@300;400;500;700&family=Inter:wght@300;400;500;600;700&family=JetBrains+Mono:wght@400;500&display=swap" rel="stylesheet">
<style>
*{box-sizing:border-box;margin:0;padding:0}
*{-webkit-font-smoothing:antialiased;-moz-osx-font-smoothing:grayscale}
html{-webkit-text-size-adjust:100%%;text-size-adjust:100%%}
input,select,textarea,button{font-family:inherit}
/* ── YouTube 2026 "Nocturn" (default) ── */
:root,[data-theme="youtube-dark"]{
  --bg:#0f0f0f;--surface:#212121;--surface-hover:#2a2a2a;--surface-glass:#212121;
  --border:#303030;--border-subtle:rgba(255,255,255,0.06);--border-hover:rgba(255,0,51,0.3);
  --text:#f1f1f1;--text-secondary:#aaaaaa;--text-muted:#717171;--text-faint:rgba(113,113,113,0.5);
  --primary:#ff0033;--primary-glow:0 0 8px rgba(255,0,51,0.35),0 0 20px rgba(255,0,51,0.12);--primary-bg:rgba(255,0,51,0.1);
  --primary-gradient:linear-gradient(135deg,#ff0033,#ff00d4);
  --success:#2ba640;--success-bg:rgba(43,166,64,0.12);--success-text:#4ade80;
  --danger:#ff4e45;--danger-bg:rgba(255,78,69,0.12);--danger-text:#ff7b74;
  --warning:#f59e0b;--warning-bg:rgba(245,158,11,0.1);--warning-text:#fcd34d;
  --orange:#fb923c;--orange-bg:rgba(249,115,22,0.1);
  --sidebar-bg:#0f0f0f;--sidebar-active:rgba(255,255,255,0.08);
  --card-shadow:0 4px 16px rgba(0,0,0,0.5);--input-bg:#181818;
  --badge-muted-bg:rgba(255,255,255,0.08);
  --tag-ch-bg:rgba(170,130,255,0.12);--tag-ch-border:rgba(170,130,255,0.15);--tag-ch-text:#c4b5fd;
  --font:'Roboto',system-ui,sans-serif;--btn-radius:999px;--card-radius:12px;--input-radius:999px;--select-radius:8px;
  --ambient-warm:rgba(255,160,60,0.08);--ambient-glow-active:0 0 20px rgba(255,0,51,0.10),inset 0 0 20px rgba(255,0,51,0.03);
  --ambient-glow-error:0 0 16px rgba(239,68,68,0.12);--thumb-failed-tint:rgba(239,68,68,0.25);
}
[data-theme="youtube-light"]{
  --bg:#ffffff;--surface:#f2f2f2;--surface-hover:#e8e8e8;--surface-glass:#f2f2f2;
  --border:#d9d9d9;--border-subtle:rgba(0,0,0,0.06);--border-hover:rgba(255,0,0,0.3);
  --text:#0f0f0f;--text-secondary:#606060;--text-muted:#909090;--text-faint:rgba(96,96,96,0.4);
  --primary:#ff0000;--primary-glow:0 0 6px rgba(255,0,0,0.2),0 0 16px rgba(255,0,0,0.06);--primary-bg:rgba(255,0,0,0.06);
  --primary-gradient:linear-gradient(135deg,#ff0000,#cc0000);
  --success:#1b8c33;--success-bg:rgba(27,140,51,0.08);--success-text:#1b8c33;
  --danger:#cc0000;--danger-bg:rgba(204,0,0,0.06);--danger-text:#cc0000;
  --warning:#b45309;--warning-bg:rgba(180,83,9,0.06);--warning-text:#b45309;
  --orange:#c2410c;--orange-bg:rgba(194,65,12,0.06);
  --sidebar-bg:#ffffff;--sidebar-active:rgba(0,0,0,0.05);
  --card-shadow:0 2px 8px rgba(0,0,0,0.06);--input-bg:#ffffff;
  --badge-muted-bg:rgba(0,0,0,0.05);
  --tag-ch-bg:rgba(120,80,220,0.08);--tag-ch-border:rgba(120,80,220,0.1);--tag-ch-text:#6d28d9;
  --font:'Roboto',system-ui,sans-serif;--btn-radius:999px;--card-radius:12px;--input-radius:999px;--select-radius:8px;
  --ambient-warm:rgba(255,160,60,0.06);--ambient-glow-active:0 0 16px rgba(255,0,0,0.06),inset 0 0 16px rgba(255,0,0,0.02);
  --ambient-glow-error:0 0 12px rgba(220,38,38,0.08);--thumb-failed-tint:rgba(220,38,38,0.18);
}
/* ── Classic "Obsidian Glass" ── */
[data-theme="classic-dark"]{
  --bg:#020617;--surface:#0f172a;--surface-hover:#1e293b;--surface-glass:rgba(15,23,42,0.7);
  --border:#1e293b;--border-subtle:rgba(255,255,255,0.04);--border-hover:rgba(59,130,246,0.25);
  --text:#f8fafc;--text-secondary:#94a3b8;--text-muted:#475569;--text-faint:rgba(71,85,105,0.4);
  --primary:#3b82f6;--primary-glow:0 0 8px rgba(59,130,246,0.4),0 0 24px rgba(59,130,246,0.15);--primary-bg:rgba(59,130,246,0.08);
  --primary-gradient:linear-gradient(135deg,#3b82f6,#22c55e);
  --success:#10b981;--success-bg:rgba(16,185,129,0.12);--success-text:#6ee7b7;
  --danger:#ef4444;--danger-bg:rgba(239,68,68,0.12);--danger-text:#fca5a5;
  --warning:#f59e0b;--warning-bg:rgba(245,158,11,0.12);--warning-text:#fcd34d;
  --orange:#fb923c;--orange-bg:rgba(249,115,22,0.12);
  --sidebar-bg:rgba(2,6,23,0.95);--sidebar-active:rgba(59,130,246,0.08);
  --card-shadow:0 8px 32px rgba(0,0,0,0.4);--input-bg:rgba(15,23,42,0.8);
  --badge-muted-bg:rgba(30,41,59,0.6);
  --tag-ch-bg:rgba(167,139,250,0.1);--tag-ch-border:rgba(167,139,250,0.15);--tag-ch-text:#a78bfa;
  --font:'Inter',system-ui,sans-serif;--btn-radius:10px;--card-radius:16px;--input-radius:10px;--select-radius:10px;
  --ambient-warm:rgba(59,130,246,0.06);--ambient-glow-active:0 0 20px rgba(59,130,246,0.12),inset 0 0 20px rgba(59,130,246,0.04);
  --ambient-glow-error:0 0 16px rgba(239,68,68,0.12);--thumb-failed-tint:rgba(239,68,68,0.2);
}
[data-theme="classic-light"]{
  --bg:#f8fafc;--surface:#ffffff;--surface-hover:#f1f5f9;--surface-glass:rgba(255,255,255,0.85);
  --border:#e2e8f0;--border-subtle:rgba(0,0,0,0.04);--border-hover:rgba(59,130,246,0.3);
  --text:#0f172a;--text-secondary:#64748b;--text-muted:#94a3b8;--text-faint:rgba(100,116,139,0.4);
  --primary:#2563eb;--primary-glow:0 0 6px rgba(37,99,235,0.2),0 0 16px rgba(37,99,235,0.08);--primary-bg:rgba(37,99,235,0.06);
  --primary-gradient:linear-gradient(135deg,#2563eb,#059669);
  --success:#059669;--success-bg:rgba(5,150,105,0.08);--success-text:#059669;
  --danger:#dc2626;--danger-bg:rgba(220,38,38,0.06);--danger-text:#dc2626;
  --warning:#d97706;--warning-bg:rgba(217,119,6,0.06);--warning-text:#d97706;
  --orange:#ea580c;--orange-bg:rgba(234,88,12,0.06);
  --sidebar-bg:rgba(255,255,255,0.95);--sidebar-active:rgba(37,99,235,0.05);
  --card-shadow:0 4px 6px -1px rgba(0,0,0,0.05);--input-bg:#f8fafc;
  --badge-muted-bg:rgba(241,245,249,0.8);
  --tag-ch-bg:rgba(139,92,246,0.06);--tag-ch-border:rgba(139,92,246,0.1);--tag-ch-text:#6d28d9;
  --font:'Inter',system-ui,sans-serif;--btn-radius:10px;--card-radius:16px;--input-radius:10px;--select-radius:10px;
  --ambient-warm:rgba(59,130,246,0.04);--ambient-glow-active:0 0 16px rgba(37,99,235,0.08),inset 0 0 16px rgba(37,99,235,0.02);
  --ambient-glow-error:0 0 12px rgba(220,38,38,0.08);--thumb-failed-tint:rgba(220,38,38,0.15);
}
body{font-family:var(--font);background:var(--bg);color:var(--text);min-height:100vh;transition:background 0.3s,color 0.3s,font-family 0.3s;letter-spacing:-0.01em}
body::before{display:none}
[data-theme="classic-dark"] body::before,[data-theme="classic-light"] body::before{display:block;content:'';position:fixed;inset:0;background:radial-gradient(ellipse at 20%% 0%%,rgba(59,130,246,0.06) 0%%,transparent 50%%),radial-gradient(ellipse at 80%% 100%%,rgba(124,58,237,0.04) 0%%,transparent 50%%);pointer-events:none;z-index:0}
[data-theme="classic-light"] body::before{display:none}
[data-theme="classic-dark"] .card,[data-theme="classic-light"] .card{backdrop-filter:blur(12px);-webkit-backdrop-filter:blur(12px);background:var(--surface-glass)}
[data-theme="classic-light"] .card{border:none;box-shadow:var(--card-shadow)}
[data-theme="classic-light"] .thumb-wrap{background:#f1f5f9}
[data-theme="youtube-light"] .thumb-wrap{background:#e8e8e8}
/* ── Sidebar ── */
.sidebar{position:fixed;top:0;left:0;width:220px;height:100vh;background:var(--sidebar-bg);border-right:1px solid var(--border-subtle);display:flex;flex-direction:column;z-index:200;padding:0;transition:width 0.2s,background 0.3s}
.sidebar.collapsed{width:56px}
.sidebar.collapsed .nav-label,.sidebar.collapsed .sidebar-label,.sidebar.collapsed .count,.sidebar.collapsed .logo-text,.sidebar.collapsed .theme-toggle,.sidebar.collapsed .status-dot{display:none}
.sidebar.collapsed .sidebar-logo{padding:16px 12px;text-align:center}
.sidebar-logo{padding:20px 16px 16px;font-size:20px;font-weight:700;color:var(--text);letter-spacing:-0.5px;display:flex;align-items:center;justify-content:space-between;border-bottom:1px solid var(--border-subtle);margin-bottom:4px}
.logo-text{white-space:nowrap}
.logo-text b{color:var(--primary);font-weight:700}
.logo-icon{display:inline-flex;align-items:center;justify-content:center;width:28px;height:20px;background:var(--primary);border-radius:6px;color:#fff;font-size:11px;margin-right:6px}
.sidebar-toggle{background:none;border:none;color:var(--text-muted);font-size:14px;cursor:pointer;padding:6px;border-radius:8px;transition:all 0.15s}
.sidebar-toggle:hover{color:var(--text-secondary);background:var(--surface-hover)}
.sidebar-section{padding:0 10px;margin-bottom:4px}
.sidebar-label{font-size:10px;font-weight:600;letter-spacing:1px;text-transform:uppercase;color:var(--text-faint);padding:14px 8px 6px}
.nav-tab{position:relative;display:flex;align-items:center;gap:10px;width:100%%;background:none;border:none;color:var(--text-secondary);font-size:13px;font-weight:500;padding:10px 12px;border-radius:10px;cursor:pointer;transition:all 0.15s;text-align:left}
.nav-tab:hover{color:var(--text);background:var(--surface-hover)}
.nav-tab.active{color:var(--text);background:var(--sidebar-active);font-weight:600}
.nav-tab .icon{font-size:16px;width:20px;text-align:center;flex-shrink:0}
.nav-tab .count{margin-left:auto;font-size:10px;color:var(--text-muted);font-weight:500;background:var(--surface-hover);padding:1px 7px;border-radius:99px}
.status-dot{display:inline-block;width:7px;height:7px;border-radius:50%%;margin-left:auto;flex-shrink:0}
.status-dot.ok{background:#2ba640;box-shadow:0 0 6px rgba(43,166,64,0.5);animation:pulse-gentle 3s infinite}
@keyframes pulse-gentle{0%%,100%%{box-shadow:0 0 6px rgba(43,166,64,0.5)}50%%{box-shadow:0 0 12px rgba(43,166,64,0.7)}}
.status-dot.warn{background:var(--warning);box-shadow:0 0 8px rgba(245,158,11,0.5);animation:pulse 1.5s infinite}
.status-dot.err{background:var(--danger);box-shadow:0 0 8px rgba(239,68,68,0.5)}
.sidebar-footer{margin-top:auto;padding:16px;border-top:1px solid var(--border-subtle)}
/* ── Theme toggle ── */
.theme-toggle{background:none;border:1px solid var(--border-subtle);color:var(--text-secondary);padding:6px 10px;border-radius:8px;font-size:13px;cursor:pointer;transition:all 0.15s;width:100%%}
.theme-toggle:hover{background:var(--surface-hover);color:var(--text)}
/* ── Main area ── */
.main{margin-left:220px;padding:28px 32px;min-height:100vh;position:relative;z-index:1;transition:margin-left 0.2s}
.sidebar.collapsed ~ .main{margin-left:56px}
.page-title{font-size:20px;font-weight:500;color:var(--text);margin-bottom:18px;letter-spacing:-0.02em}
.tab-content{display:none}.tab-content.active{display:block}
/* ── Glass cards ── */
.card{background:var(--surface);border:1px solid var(--border-subtle);border-radius:var(--card-radius);padding:20px;margin-bottom:16px;transition:background 0.3s}
.card-header{display:flex;align-items:center;justify-content:space-between;margin-bottom:16px;flex-wrap:wrap;gap:8px 12px}
.card-title{font-size:15px;font-weight:600;color:var(--text);letter-spacing:-0.2px}
/* ── Forms ── */
.form-row{display:grid;grid-template-columns:140px 1fr;gap:10px;margin-bottom:12px;align-items:end}
.form-row-3{display:grid;grid-template-columns:140px 1fr 160px;gap:10px;margin-bottom:12px;align-items:end}
label{font-size:13px;color:var(--text-secondary);margin-bottom:3px;display:block;font-weight:500}
select,input[type=text],textarea{width:100%%;background:var(--input-bg);border:1px solid var(--border);border-radius:var(--input-radius);padding:8px 16px;color:var(--text);font-size:14px;font-family:inherit;transition:border-color 0.2s,background 0.3s}
textarea{border-radius:12px}
select{border-radius:var(--select-radius);padding:8px 12px}
select:focus,input:focus,textarea:focus{outline:none;border-color:var(--text-muted)}
/* ── Buttons ── */
button{border:none;border-radius:var(--btn-radius);font-weight:500;font-size:13px;cursor:pointer;transition:all 0.15s;font-family:inherit}
.btn-primary{background:var(--primary);color:#fff;padding:9px 22px;letter-spacing:0.02em}
.btn-primary:hover{filter:brightness(1.15);transform:translateY(-1px)}
.btn-sm{padding:5px 14px;font-size:12px;border-radius:var(--btn-radius);transition:all 0.15s}
.btn-sm:hover{filter:brightness(1.1)}
.btn-blue{background:var(--primary-bg);color:var(--primary);border:1px solid rgba(59,130,246,0.2)}
.btn-blue:hover{box-shadow:0 0 12px var(--primary-glow)}
.btn-green{background:var(--success-bg);color:var(--success-text);border:1px solid rgba(16,185,129,0.2)}
.btn-green:hover{box-shadow:0 0 12px rgba(16,185,129,0.15)}
.btn-orange{background:var(--orange-bg);color:var(--orange);border:1px solid rgba(249,115,22,0.2)}
.btn-orange:hover{box-shadow:0 0 12px rgba(249,115,22,0.15)}
.btn-red{background:var(--danger-bg);color:var(--danger-text);border:1px solid rgba(239,68,68,0.2)}
.btn-gray{background:var(--badge-muted-bg);color:var(--text-secondary);border:1px solid var(--border-subtle)}
.btn-gray:hover{background:var(--surface-hover)}
/* ── Tables ── */
.table-wrap{overflow-x:auto}
table{width:100%%;border-collapse:collapse;font-size:13px}
th{color:var(--text-muted);font-weight:500;padding:10px 10px;border-bottom:1px solid var(--border-subtle);text-align:left;white-space:nowrap;font-size:12px}
td{padding:10px 10px;border-bottom:1px solid var(--border-subtle);vertical-align:top;max-width:300px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;transition:background 0.15s}
tr:last-child td{border-bottom:none}
tr:hover td{background:var(--surface-hover)}
tr:hover .row-actions{opacity:1}
.row-actions{opacity:0.4;transition:opacity 0.2s}
/* ── Badges & tags ── */
.badge{display:inline-flex;align-items:center;gap:5px;border-radius:999px;padding:3px 10px;font-size:11px;font-weight:600;white-space:nowrap}
.badge-queued{background:var(--primary-bg);color:var(--primary)}
.badge-running{background:var(--warning-bg);color:var(--warning)}
.badge-running::before{content:'';width:6px;height:6px;border-radius:50%%;background:var(--primary);animation:pulse 1.5s infinite}
.badge-succeeded{background:var(--success-bg);color:var(--success)}
.badge-failed{background:var(--danger-bg);color:var(--danger-text)}
.badge-pending{background:var(--badge-muted-bg);color:var(--text-secondary)}
.badge-downloading{background:var(--primary-bg);color:var(--primary)}
.badge-downloading::before{content:'';width:6px;height:6px;border-radius:50%%;background:var(--primary);animation:pulse 1.5s infinite}
.badge-done{background:var(--success-bg);color:var(--success)}
.badge-done::before{content:'';width:6px;height:6px;border-radius:50%%;background:var(--success)}
.badge-missing{background:var(--orange-bg);color:var(--orange)}
.badge-enabled{background:var(--success-bg);color:var(--success)}
.badge-enabled::before{content:'';width:6px;height:6px;border-radius:50%%;background:var(--success)}
.badge-disabled{background:var(--badge-muted-bg);color:var(--text-secondary)}
@keyframes pulse{0%%,100%%{opacity:1}50%%{opacity:0.3}}
@keyframes shimmer{0%%{background-position:-200%% 0}100%%{background-position:200%% 0}}
.badge-running,.badge-downloading{position:relative;overflow:hidden}
.badge-running::after,.badge-downloading::after{content:'';position:absolute;inset:0;background:linear-gradient(90deg,transparent,rgba(255,0,51,0.08),transparent);background-size:200%% 100%%;animation:shimmer 2s infinite}
/* ── Proximal awareness ── */
@keyframes breathe{0%%,100%%{box-shadow:var(--ambient-glow-active)}50%%{box-shadow:0 0 30px rgba(255,160,60,0.12),inset 0 0 30px rgba(255,160,60,0.04)}}
@keyframes thumb-arriving{0%%,100%%{filter:saturate(0.5) brightness(0.85)}50%%{filter:saturate(0.7) brightness(1)}}
@keyframes activity-flow{0%%{background-position:-200%% 0}100%%{background-position:200%% 0}}
@keyframes nav-breathe{0%%,100%%{opacity:0.4}50%%{opacity:1}}
.source-card.source-active{animation:breathe 3s ease-in-out infinite}
.source-count{font-size:11px;color:var(--text-muted);margin-left:auto;white-space:nowrap;font-family:'JetBrains Mono',ui-monospace,monospace}
.source-progress{height:3px;border-radius:2px;background:var(--border-subtle);overflow:hidden;margin:6px 0;position:relative}
.source-progress-fill{height:100%%;border-radius:2px;background:var(--primary-gradient);transition:width 0.6s ease}
.source-progress-active .source-progress-fill{position:relative;overflow:hidden}
.source-progress-active .source-progress-fill::after{content:'';position:absolute;inset:0;background:linear-gradient(90deg,transparent,rgba(255,255,255,0.15),transparent);background-size:200%% 100%%;animation:activity-flow 2s linear infinite}
.sr-only{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}
/* Thumbnail-as-status */
.thumb-wrap.thumb-pending img{filter:saturate(0.35) brightness(0.7);transition:filter 0.6s}
.thumb-wrap.thumb-downloading img{animation:thumb-arriving 2.5s ease-in-out infinite}
.thumb-wrap.thumb-downloading::after{content:'';position:absolute;inset:0;background:linear-gradient(90deg,transparent,rgba(255,255,255,0.06),transparent);background-size:200%% 100%%;animation:shimmer 2s infinite;border-radius:8px;pointer-events:none}
.thumb-wrap.thumb-done img{filter:none;transition:filter 0.6s}
.thumb-wrap.thumb-failed{box-shadow:inset -3px -3px 0 var(--thumb-failed-tint)}
.thumb-wrap.thumb-failed img{filter:saturate(0.6) brightness(0.9)}
.thumb-wrap.thumb-missing{border:2px dashed var(--text-muted);opacity:0.35}
.thumb-wrap.thumb-missing img{filter:saturate(0.15) brightness(0.5)}
.media-hover-status{opacity:0;font-size:11px;color:var(--text-muted);transition:opacity 0.2s}
.media-row:hover .media-hover-status{opacity:1}
.media-failed-reason{font-size:11px;color:var(--danger-text);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;letter-spacing:0}
/* Activity river */
.activity-river{height:3px;border-radius:2px;margin-bottom:16px;background:var(--border-subtle);overflow:hidden;transition:opacity 0.6s}
.activity-river.flowing{background:linear-gradient(90deg,transparent,var(--primary),transparent);background-size:200%% 100%%;animation:activity-flow 2.5s linear infinite;opacity:0.6}
.activity-river.flowing-fast{animation-duration:1.2s;opacity:0.8}
.activity-river.has-errors{background:linear-gradient(90deg,transparent,var(--danger),var(--warning),transparent);background-size:200%% 100%%;animation:activity-flow 3s linear infinite}
.activity-river.idle{opacity:0;height:1px}
/* Task row atmosphere */
tr[data-status="succeeded"] td{opacity:0.4;transition:opacity 0.3s}
tr[data-status="succeeded"]:hover td{opacity:0.8}
tr[data-status="running"]{box-shadow:inset 3px 0 0 var(--primary)}
tr[data-status="failed"]{box-shadow:inset 3px 0 0 var(--danger)}
tr[data-status="queued"] td{opacity:0.6}
/* Sidebar activity dots */
.nav-pulse{display:inline-block;width:6px;height:6px;border-radius:50%%;margin-left:auto;flex-shrink:0;background:var(--text-muted);opacity:0.3;transition:all 0.6s}
.nav-pulse.active{background:var(--primary);opacity:1;animation:nav-breathe 2.5s ease-in-out infinite;box-shadow:0 0 8px rgba(255,0,51,0.3)}
.nav-pulse.attention{background:var(--danger);opacity:1;animation:nav-breathe 1.5s ease-in-out infinite;box-shadow:0 0 8px rgba(239,68,68,0.4)}
.nav-pulse.settled{background:var(--success);opacity:0.5}
/* ── Empty state ── */
/* ── Skeleton loader ── */
.skeleton{border-radius:8px;background:linear-gradient(90deg,var(--surface) 25%%,var(--surface-hover) 50%%,var(--surface) 75%%);background-size:200%% 100%%;animation:skeleton-shimmer 1.5s infinite}
@keyframes skeleton-shimmer{0%%{background-position:200%% 0}100%%{background-position:-200%% 0}}
.skeleton-row{display:flex;align-items:center;gap:14px;padding:12px 0}
.skeleton-thumb{width:120px;height:68px;border-radius:10px}
.skeleton-text{height:14px;border-radius:4px}
.skeleton-text.w60{width:60%%}
.skeleton-text.w30{width:30%%}
.skeleton-text.w20{width:20%%}
.empty-state{text-align:center;padding:48px 24px}
.empty-state .empty-icon{font-size:40px;margin-bottom:12px;opacity:0.3}
.empty-state .empty-text{color:var(--text-secondary);font-size:14px}
.empty-state .empty-sub{color:var(--text-muted);font-size:12px;margin-top:4px}
.tag{display:inline-flex;align-items:center;background:var(--badge-muted-bg);border:1px solid var(--border-subtle);border-radius:999px;padding:2px 8px;font-size:11px;color:var(--primary);transition:background 0.3s}
.src-title{font-weight:600;color:var(--text);margin-bottom:3px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:14px}
.src-meta{color:var(--text-muted);font-size:12px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.input-container{max-width:800px}
.tags{display:flex;gap:4px;flex-wrap:wrap;margin:3px 0}
/* ── Source cards ── */
.source-card{background:linear-gradient(135deg,var(--surface) 0%%,var(--surface) calc(100%% - var(--warmth,0%%)),var(--ambient-warm) 100%%);border:1px solid var(--border-subtle);border-radius:var(--card-radius);padding:18px;margin-bottom:10px;transition:background 0.8s,box-shadow 0.8s;cursor:default;display:flex;gap:14px}
.source-card:hover{background:var(--surface-hover)}
.source-card:hover .card-actions{opacity:1;transform:translateY(0)}
.source-card .card-actions{opacity:0;transform:translateY(6px);transition:all 0.25s ease;margin-top:12px;display:flex;gap:6px;flex-wrap:wrap;align-items:center}
.source-card .source-header{display:flex;align-items:center;gap:10px;margin-bottom:6px}
.source-card .source-header .src-title{font-size:15px;flex:1}
.source-url{color:var(--text-muted);font-size:12px;text-decoration:none;transition:color 0.15s}
.source-url:hover{color:var(--primary)}
[data-theme="dark"] .source-url{color:#64748b}
.progress-bar{height:4px;border-radius:2px;background:var(--border-subtle);overflow:hidden;margin:8px 0}
.progress-bar .fill{height:100%%;border-radius:2px;background:var(--primary-gradient);transition:width 0.4s ease}
.stat-num{font-family:'JetBrains Mono',ui-monospace,monospace;font-size:12px;color:var(--text-secondary);letter-spacing:-0.3px}
/* Kind badges with tinted backgrounds */
.tag-video{background:var(--badge-muted-bg);border-color:var(--border-subtle);color:var(--text-secondary)}
.tag-channel{background:var(--tag-ch-bg);border-color:var(--tag-ch-border);color:var(--tag-ch-text)}
.tag-playlist{background:var(--primary-bg);border-color:rgba(59,130,246,0.12);color:var(--primary)}
[data-theme="light"] .thumb-wrap{background:#e8e8e8}
/* More actions menu */
.more-btn{background:none;border:1px solid rgba(255,255,255,0.06);color:#475569;padding:4px 8px;font-size:14px;border-radius:8px;cursor:pointer;transition:all 0.15s;line-height:1}
.more-btn:hover{color:#94a3b8;background:rgba(255,255,255,0.04);border-color:rgba(255,255,255,0.1)}
.actions-popover{display:none;position:absolute;right:0;top:100%%;background:rgba(15,23,42,0.95);backdrop-filter:blur(16px);border:1px solid rgba(255,255,255,0.08);border-radius:12px;padding:8px;min-width:180px;box-shadow:0 12px 40px rgba(0,0,0,0.5);z-index:50}
.actions-popover.open{display:block}
.actions-popover button{width:100%%;text-align:left;padding:7px 10px;border-radius:8px;background:none;color:#94a3b8;font-size:12px;font-weight:500;border:none}
.actions-popover button:hover{background:rgba(255,255,255,0.05);color:#e2e8f0}
/* ── Media thumbnails ── */
.thumb-wrap{position:relative;width:168px;min-width:168px;aspect-ratio:16/9;border-radius:8px;overflow:hidden;background:var(--surface)}
.thumb-wrap img{width:100%%;height:100%%;object-fit:cover;display:block}
.thumb-status{position:absolute;bottom:4px;right:4px;width:18px;height:18px;border-radius:50%%;display:flex;align-items:center;justify-content:center;font-size:10px;backdrop-filter:blur(4px);border:1px solid rgba(255,255,255,0.1)}
.thumb-status.st-done{background:rgba(20,83,45,0.8);color:#86efac}
.thumb-status.st-pending{background:rgba(30,41,59,0.8);color:#94a3b8}
.thumb-status.st-failed{background:rgba(69,10,10,0.8);color:#fca5a5}
.thumb-status.st-downloading{background:rgba(59,29,0,0.8);color:#fb923c}
.thumb-status.st-missing{background:rgba(67,20,7,0.8);color:#fb923c}
.media-info{display:flex;flex-direction:column;gap:3px;min-width:0;flex:1}
.media-info .m-title{font-weight:500;color:var(--text);font-size:14px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;line-height:1.4;letter-spacing:-0.02em}
.media-info .m-sub{font-size:12px;color:var(--text-muted);letter-spacing:0}
.media-row{display:flex;align-items:center;gap:14px;padding:10px 0;border-bottom:1px solid var(--border-subtle);transition:background 0.15s}
.media-row:last-child{border-bottom:none}
.media-row:hover{background:var(--surface-hover)}
.media-row:hover .row-actions{opacity:1}
.media-row .row-actions{opacity:0.3;transition:opacity 0.2s;display:flex;gap:6px;align-items:center;flex-shrink:0}
.filter-bar{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.filter-bar select{width:auto;min-width:0;flex-shrink:1}
.filter-bar .filter-search{width:auto;min-width:0;flex:1 1 150px;max-width:240px}
.filter-group{display:inline-flex;align-items:center;gap:6px}
/* ── Toast ── */
#toast{position:fixed;bottom:24px;right:24px;z-index:999;display:flex;flex-direction:column;gap:8px;pointer-events:none}
.toast-msg{background:var(--surface);border:1px solid var(--border-subtle);border-radius:var(--card-radius);padding:10px 20px;font-size:13px;max-width:400px;pointer-events:auto;animation:tslide .25s ease;box-shadow:0 4px 24px rgba(0,0,0,0.3);color:var(--text)}
.toast-ok{color:var(--success-text)}
.toast-err{color:var(--danger-text)}
.toast-info{color:var(--primary)}
@keyframes tslide{from{opacity:0;transform:translateY(10px)}to{opacity:1;transform:translateY(0)}}
.empty{color:var(--text-secondary);text-align:center;padding:32px;font-size:13px}
/* ── Pager ── */
.pager{display:flex;align-items:center;gap:8px;padding:10px 0;font-size:12px;color:var(--text-muted)}
.pager select{background:var(--input-bg);border:1px solid var(--border);border-radius:8px;padding:4px 6px;color:var(--text);font-size:11px;width:auto;min-width:0}
.pager button{background:var(--badge-muted-bg);border:1px solid var(--border);border-radius:8px;padding:4px 12px;color:var(--text-secondary);font-size:12px;cursor:pointer}
.pager button:hover:not(:disabled){color:var(--text)}
.pager button:disabled{opacity:0.3;cursor:default}
/* ── Responsive ── */
/* ── Tablet (<=1024px) ── */
@media(max-width:1024px){
  .main{padding:20px 16px}
  .input-container{max-width:100%%}
  .card{padding:16px}
  .source-card{padding:16px}
  td{max-width:200px}
}
/* ── Phone (<=768px) ── */
@media(max-width:768px){
  .sidebar{width:56px}
  .sidebar .nav-label,.sidebar-label,.logo-text,.nav-tab .count,.sidebar-toggle,.status-dot,.theme-toggle{display:none}
  .sidebar-logo{padding:14px 10px;text-align:center}
  .main{margin-left:56px;padding:12px}
  .page-title{font-size:18px;margin-bottom:14px}
  .card{padding:14px;border-radius:12px;margin-bottom:14px}
  .card-header{flex-direction:column;align-items:flex-start;gap:8px}
  .filter-bar{width:100%%;flex-wrap:wrap}
  .filter-bar select{flex:1;min-width:80px}
  .filter-bar .filter-search{flex:1 1 100%%;max-width:none}
  .filter-bar .src-meta{font-size:11px}
  .form-row,.form-row-3{grid-template-columns:1fr}
  .source-card{padding:14px}
  .source-card .source-header{flex-wrap:wrap}
  .source-card .card-actions{opacity:1;transform:none}
  .media-row{flex-wrap:wrap;gap:10px}
  .thumb-wrap{width:100%%;min-width:0;max-width:200px}
  .media-row .row-actions{opacity:1;width:100%%}
  .table-wrap{font-size:12px}
  td{max-width:150px;padding:8px 6px}
  th{padding:8px 6px;font-size:10px}
  .pager{flex-wrap:wrap;justify-content:center}
  .btn-primary{padding:8px 14px;font-size:12px}
  .btn-sm{font-size:11px;padding:3px 8px}
}
/* ── Small phone (<=480px) ── */
@media(max-width:480px){
  .sidebar{width:0;border:none}
  .sidebar.show-mobile{width:220px;position:fixed;z-index:300}
  .main{margin-left:0;padding:10px}
  .page-title{font-size:16px}
  .card{padding:12px;border-radius:10px}
  .thumb-wrap{max-width:160px}
  .media-info .m-title{font-size:13px}
}
</style>
</head>
<body>
<aside class="sidebar" id="sidebar">
  <div class="sidebar-logo"><span class="logo-text"><span class="logo-icon">&#9654;</span>Yt<b>Vault</b></span><button class="sidebar-toggle" onclick="toggleSidebar()" title="Toggle sidebar">&#9776;</button></div>
  <div class="sidebar-section">
    <div class="sidebar-label">Main</div>
    <button class="nav-tab" id="tab-btn-sources" onclick="showTab('sources')"><span class="icon">&#9881;</span> <span class="nav-label">Sources</span> <span class="count">%d</span></button>
    <button class="nav-tab" id="tab-btn-media" onclick="showTab('media')"><span class="icon">&#9654;</span> <span class="nav-label">Media</span> <span class="nav-pulse" id="nav-media-pulse" aria-label="%d media"></span></button>
    <button class="nav-tab" id="tab-btn-tasks" onclick="showTab('tasks')"><span class="icon">&#9889;</span> <span class="nav-label">Tasks</span> <span class="nav-pulse" id="nav-tasks-pulse" aria-label="%d tasks"></span></button>
    <button class="nav-tab" id="tab-btn-schedules" onclick="showTab('schedules')"><span class="icon">&#128337;</span> <span class="nav-label">Schedules</span> <span class="count">%d</span></button>
  </div>
  <div class="sidebar-section">
    <div class="sidebar-label">System</div>
    <button class="nav-tab" id="tab-btn-cookies" onclick="showTab('cookies')"><span class="icon">&#128274;</span> <span class="nav-label">Cookies</span> %s</button>
    <button class="nav-tab" id="tab-btn-settings" onclick="showTab('settings')"><span class="icon">&#9881;</span> <span class="nav-label">Settings</span></button>
  </div>
  <div class="sidebar-footer">
    <button class="theme-toggle" onclick="toggleDarkLight()" id="theme-btn">&#9790; Dark</button>
  </div>
</aside>
<div id="toast"></div>
<div class="main">

<span id="tab-btn-new" style="display:none"></span>
<div id="tab-new" class="tab-content">
  <div style="display:flex;align-items:center;gap:12px;margin-bottom:18px">
    <button class="btn-sm btn-gray" onclick="showTab('sources')" title="Back to Sources">&#8592; Back</button>
    <h1 class="page-title" style="margin-bottom:0">Add New Source</h1>
  </div>
  <div class="card">
    <div class="card-header"><span class="card-title">Search YouTube</span></div>
    <div class="input-container" style="display:flex;gap:8px;margin-bottom:12px">
      <input type="text" id="search-q" placeholder="Search YouTube by keywords…" style="flex:1;backdrop-filter:blur(10px)" onkeydown="if(event.key==='Enter')searchYT()">
      <button class="btn-primary" onclick="withLoading(this,searchYT)">Search</button>
    </div>
    <div id="search-results" style="display:none">
      <div id="search-tbody"></div>
    </div>
  </div>
  <div class="card">
    <div class="card-header"><span class="card-title">Add Source</span></div>
    <input type="hidden" id="kind" value="video">
    <div class="form-row input-container">
      <label>YouTube URL</label>
      <div style="display:flex;gap:8px;align-items:center">
        <input type="text" id="url" placeholder="https://www.youtube.com/..." style="flex:1" onkeydown="if(event.key==='Enter')submitForm()" oninput="autoDetectKind()">
        <span id="detected-kind" class="badge badge-pending" style="white-space:nowrap"></span>
      </div>
    </div>
    <div id="add-dateafter-wrap" style="display:none" class="form-row">
      <label>Date filter</label>
      <select id="add-dateafter">%s</select>
    </div>
    <div id="collection-wrap" style="display:none" class="form-row">
      <label>Add to</label>
      <select id="collection-select" onchange="onCollectionChange()">
        <option value="">Standalone video</option>
        %s
        <option value="__new__">+ New collection...</option>
      </select>
    </div>
    <div id="new-collection-wrap" style="display:none" class="form-row">
      <label>Collection name</label>
      <input type="text" id="new-collection-name" placeholder="My Playlist Name">
    </div>
    <div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;margin-bottom:12px">
      <label style="display:flex;align-items:center;gap:4px;font-size:12px;color:var(--text-secondary);cursor:pointer">
        <input type="checkbox" id="auto-download" style="width:auto;margin:0" checked> Auto-download after scan
      </label>
    </div>
    <div id="new-sched-wrap" style="display:none;margin-bottom:12px">
      <div style="font-size:13px;font-weight:600;color:var(--text);margin-bottom:8px">Options</div>
      <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:8px">
        <label style="display:flex;align-items:center;gap:4px;font-size:12px;color:var(--text-secondary);cursor:pointer">
          <input type="checkbox" id="new-sched-enabled" style="width:auto;margin:0"> Enable recurring scan
        </label>
        <select id="new-sched-interval" style="width:auto;padding:4px 8px;font-size:12px" title="How often to scan for new videos">
          <option value="6">Every 6h</option><option value="12">Every 12h</option>
          <option value="24" selected>Every 24h</option><option value="168">Every week</option>
        </select>
      </div>
      <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
        <span class="src-meta" style="font-size:12px">Retention:</span>
        <select id="new-retention" style="width:auto;padding:4px 8px;font-size:12px" title="Auto-delete downloaded media older than this">
          <option value="0">Default</option><option value="30">30 days</option><option value="60">60 days</option>
          <option value="90">90 days</option><option value="180">180 days</option><option value="365">1 year</option>
          <option value="-1">Keep forever</option>
        </select>
      </div>
    </div>
    <div style="display:flex;align-items:center;gap:12px">
      <button class="btn-primary" onclick="withLoading(this,submitForm)">Add Source</button>
      <span id="add-status" class="src-meta"></span>
    </div>
  </div>
</div>

<div id="tab-sources" class="tab-content">
  <div style="display:flex;align-items:center;justify-content:space-between;margin-bottom:18px;flex-wrap:wrap;gap:12px">
    <h1 class="page-title" style="margin-bottom:0">Sources <span style="font-size:14px;color:var(--text-muted);font-weight:400">(%d)</span></h1>
    <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
      <div class="filter-bar">
        <span class="filter-group"><span class="src-meta">Type:</span>
        <select id="source-kind-filter" onchange="filterSources(this.value)" title="Show only sources of this type" aria-label="Filter sources by type">
          <option value="">All types</option>
          <option value="channel">Channel</option>
          <option value="playlist">Playlist</option>
          <option value="video">Video</option>
          <option value="collection">Collection</option>
        </select></span>
        <span class="filter-group"><span class="src-meta">Sort:</span>
        <select id="source-sort" onchange="sortSources(this.value)" title="Order the source list" aria-label="Sort sources">
          <option value="created-desc">Newest first</option>
          <option value="created-asc">Oldest first</option>
          <option value="title-asc">Title (A-Z)</option>
          <option value="title-desc">Title (Z-A)</option>
        </select></span>
      </div>
      <button class="btn-primary" onclick="showTab('new')">+ Create</button>
    </div>
  </div>
  <div id="sources-list">%s</div>
  <div id="sources-no-match" class="empty-state" style="display:none"><div class="empty-icon">&#128269;</div><div class="empty-text">No sources of this type</div><div class="empty-sub">Switch the type filter back to "All types" to see every source</div></div>
  <div class="pager" id="pager-sources"></div>
</div>

<div id="tab-media" class="tab-content">
  <h1 class="page-title">Media Library</h1>
  <div class="card">
    <div class="card-header">
      <span class="card-title" id="media-card-title">Media Items (%d)</span>
      <div class="filter-bar">
        <button class="btn-sm btn-green" title="Download pending, missing, and failed media shown on this page" onclick="withLoading(this,downloadAll)">Download All</button>
        <input type="text" id="media-search" class="filter-search" placeholder="Search titles" aria-label="Search media by title" autocomplete="off" oninput="searchMedia(this.value)">
        <span class="filter-group"><span class="src-meta">Source:</span>
        <select id="media-filter" onchange="filterMedia(this.value)">
          <option value="">All sources</option>%s
        </select></span>
        <span class="filter-group"><span class="src-meta">Status:</span>
        <select id="media-status-filter" onchange="filterMediaStatus(this.value)">
          <option value="">All</option><option value="pending">Pending</option><option value="downloading">Downloading</option>
          <option value="done">Done</option><option value="failed">Failed</option><option value="missing">Missing</option>
        </select></span>
        <span class="filter-group"><span class="src-meta">Sort:</span>
        <select id="media-sort" onchange="sortMedia(this.value)" title="Order the media list" aria-label="Sort media">
          <option value="downloaded-desc">Downloaded (newest)</option>
          <option value="downloaded-asc">Downloaded (oldest)</option>
          <option value="uploaded-desc">Uploaded (newest)</option>
          <option value="uploaded-asc">Uploaded (oldest)</option>
          <option value="title-asc">Title (A-Z)</option>
          <option value="title-desc">Title (Z-A)</option>
          <option value="duration-desc">Duration (longest)</option>
          <option value="duration-asc">Duration (shortest)</option>
        </select></span>
      </div>
    </div>
    <div id="media-tbody">%s</div>
    <div id="media-no-match" class="empty-state" style="display:none"><div class="empty-icon">&#128269;</div><div class="empty-text">No media match</div><div class="empty-sub">Clear the search box or widen the source and status filters</div></div>
    <div class="pager" id="pager-media"></div>
  </div>
</div>

<div id="tab-tasks" class="tab-content">
  <h1 class="page-title">Tasks</h1>
  <div class="activity-river" id="activity-river" aria-label="System activity"><span class="sr-only" id="activity-label">No active tasks</span></div>
  <div class="card">
    <div class="card-header"><div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap"><span class="card-title" id="task-card-title">Tasks (%d)</span><span id="task-queue-note" class="src-meta" data-next-start="%d" data-queued="%d" data-running="%d" data-paused-until="%d" data-pause-reason="%s"></span></div><div style="display:flex;gap:6px;flex-wrap:wrap"><select id="task-status-filter" onchange="filterTaskStatus(this.value)" style="font-size:12px;padding:3px 6px;width:auto"><option value="">All</option><option value="queued">Queued</option><option value="running">Running</option><option value="succeeded">Succeeded</option><option value="failed">Failed</option></select> <span class="filter-group"><span class="src-meta">Sort:</span><select id="task-sort" onchange="sortTasks(this.value)" title="Order the task list" aria-label="Sort tasks" style="font-size:12px;padding:3px 6px;width:auto"><option value="created-desc">Created (newest)</option><option value="created-asc">Created (oldest)</option><option value="updated-desc">Updated (newest)</option><option value="updated-asc">Updated (oldest)</option><option value="title-asc">Title (A-Z)</option><option value="title-desc">Title (Z-A)</option></select></span> <button class="btn-sm btn-orange" title="Cancel running tasks shown on this page" onclick="withLoading(this,stopRunningTasks)">Stop running</button><button class="btn-sm btn-blue" title="Retry failed download tasks shown on this page" onclick="withLoading(this,retryAllFailed)">Retry failed</button><button class="btn-sm btn-gray" title="Remove succeeded and failed tasks shown on this page" onclick="withLoading(this,clearCompletedTasks)">Clear completed</button></div></div>
    <div class="table-wrap"><table>
      <thead><tr><th>Type</th><th>Entity</th><th>Status</th><th>Created</th><th>Updated</th><th></th></tr></thead>
      <tbody id="tasks-tbody">%s</tbody>
    </table></div>
    <div class="pager" id="pager-tasks"></div>
  </div>
</div>

<div id="tab-schedules" class="tab-content">
  <h1 class="page-title">Schedules</h1>
  <div class="card">
    <div class="card-header"><span class="card-title">Schedules (%d)</span></div>
    <div class="table-wrap"><table>
      <thead><tr><th>Source</th><th>Interval</th><th>Date filter</th><th>Auto-DL</th><th>State</th><th>Last run</th><th>Next run</th><th></th></tr></thead>
      <tbody id="schedules-tbody">%s</tbody>
    </table></div>
    <div class="pager" id="pager-schedules"></div>
  </div>
</div>

<div id="tab-cookies" class="tab-content">
  <h1 class="page-title">Cookie Management</h1>
  %s
  <div class="card">
    <div class="card-header"><span class="card-title">Cookie Status</span></div>
    <div style="display:grid;grid-template-columns:140px 1fr;gap:8px 16px;font-size:13px;margin-bottom:14px">
      <span class="src-meta">Status</span><span id="ck-status">%s</span>
      <span class="src-meta">File path</span><span class="src-meta">%s</span>
      <span class="src-meta">File size</span><span class="src-meta" id="ck-size">%s</span>
      <span class="src-meta">Last modified</span><span class="src-meta" id="ck-mtime">%s</span>
    </div>
    <button class="btn-sm btn-blue" onclick="validateCookies()" id="ck-test-btn">Test Now</button>
    <button class="btn-sm btn-orange" onclick="assumeCookiesValid()" id="ck-assume-btn">I confirmed the cookies are new — keep downloading</button>
    <span id="ck-test-result" class="src-meta" style="margin-left:8px"></span>
    <p id="ck-check-note" class="src-meta" style="margin-top:8px">%s</p>
    <p style="color:#64748b;font-size:11px;margin-top:10px">Cookies must be from a <strong>logged-in</strong> YouTube session. Anonymous/visitor cookies will not work for most features. Only upload on a trusted network.</p>
  </div>

  <div class="card">
    <div class="card-header"><span class="card-title">Upload Cookies</span></div>
    <p class="src-meta" style="margin-bottom:10px">Upload a <code>cookies.txt</code> file (Netscape format) or paste cookie content below.</p>
    <div style="margin-bottom:10px">
      <label style="display:inline-block;padding:6px 14px;background:var(--badge-muted-bg);border:1px solid var(--border);border-radius:8px;cursor:pointer;font-size:13px;color:var(--primary)">
        Choose File <input type="file" id="ck-file" accept=".txt" style="display:none" onchange="document.getElementById('ck-filename').textContent=this.files[0]?.name||''">
      </label>
      <span id="ck-filename" class="src-meta" style="margin-left:8px"></span>
    </div>
    <div style="margin-bottom:10px">
      <label>Or paste content:</label>
      <textarea id="ck-paste" rows="6" style="width:100%%;background:var(--bg-input);border:1px solid var(--border);border-radius:8px;padding:8px;color:var(--text);font-family:monospace;font-size:12px;resize:vertical" placeholder="# Netscape HTTP Cookie File&#10;.youtube.com	TRUE	/	TRUE	..."></textarea>
    </div>
    <div style="display:flex;gap:8px;align-items:center">
      <button class="btn-primary" onclick="uploadCookies()">Save Cookies</button>
      <button class="btn-sm btn-orange" onclick="deleteCookies(this)">Delete Cookies</button>
      <span id="ck-upload-status" class="src-meta"></span>
    </div>
  </div>

  <div class="card">
    <div class="card-header"><span class="card-title">How to Get Cookies</span></div>
    <div style="font-size:13px;line-height:1.7">
      <details open style="margin-bottom:12px;padding:8px 12px;background:var(--badge-muted-bg);border:1px solid var(--border);border-radius:8px">
        <summary style="cursor:pointer;color:#93c5fd;font-weight:600">Automatic periodic export — cookie-sync (recommended)</summary>
        <ol style="padding-left:20px;margin-top:6px;color:#cbd5e1">
          <li>Build the host and extension bundle from the repo: <code style="background:var(--badge-muted-bg);padding:2px 6px;border-radius:4px">cd cookie-sync &amp;&amp; go build -trimpath -ldflags "-s -w" -o bin/cookie-sync-host ./cmd/cookie-sync-host &amp;&amp; ./scripts/build-extension.sh</code> (run the script in WSL/Git Bash; Windows host: add <code>.exe</code> to the output name)</li>
          <li>Copy <code>config.example.json</code> to <code>config.json</code> next to the host (restrict it to your user, <code>0600</code>). Set <code>output_path</code> to YtVault's data <code>cookies.txt</code> (e.g. <code>//&lt;NAS&gt;/&lt;share&gt;/.../data/cookies.txt</code>; set <code>smb_compat_mode</code> to <code>true</code> on SMB). It holds login credentials: restrict the share ACL and make sure the YtVault container user can read the file</li>
          <li>Register the native host and load the extension:
            <ul style="padding-left:18px;margin:4px 0">
              <li>Windows (PowerShell): <code>powershell -ExecutionPolicy Bypass -File .\install-windows.ps1 -Browser chrome -Binary .\cookie-sync-host.exe</code> (also <code>edge</code>, <code>brave</code>, <code>firefox</code>), then load <code>dist\chromium</code> unpacked at <code>chrome://extensions</code> (Developer mode → Load unpacked)</li>
              <li>macOS / Linux: <code>./scripts/install-macos.sh --browser chrome --binary ./bin/cookie-sync-host</code> or <code>./scripts/install-linux.sh --browser chrome --binary ./bin/cookie-sync-host</code>, then load <code>dist/chromium</code> (Firefox: <code>dist/firefox</code> via <code>about:debugging</code>)</li>
            </ul>
          </li>
          <li>Keep the browser logged in to YouTube. Cookies sync automatically every 30 minutes and when cookies change; YtVault detects the new file and resumes waiting tasks — no manual upload needed</li>
          <li>Verify in the extension service-worker console with <code>cookieSyncNow()</code> and <code>await chrome.storage.local.get("lastResult")</code>, then click <strong>Test Now</strong> above</li>
        </ol>
        <p class="src-meta" style="margin-top:8px;white-space:normal">macOS Safari can run <code>cookie-sync-host --config config.json --safari-cookies ...</code> manually or from a LaunchAgent. Full guides: <a href="https://github.com/AC13139/ytvault/blob/main/cookie-sync/README.md" target="_blank" rel="noopener noreferrer" style="color:#60a5fa">cookie-sync README</a> · <a href="https://github.com/AC13139/ytvault/blob/main/cookie-sync/docs/WINDOWS-CHROME.md" target="_blank" rel="noopener noreferrer" style="color:#60a5fa">Windows + Chrome</a> · <a href="https://github.com/AC13139/ytvault/blob/main/cookie-sync/docs/MACOS-SAFARI.md" target="_blank" rel="noopener noreferrer" style="color:#60a5fa">macOS + Safari</a> · <a href="https://github.com/AC13139/ytvault/blob/main/cookie-sync/docs/NAS-YTVAULT.md" target="_blank" rel="noopener noreferrer" style="color:#60a5fa">NAS / YtVault</a></p>
      </details>
      <details style="margin-bottom:10px">
        <summary style="cursor:pointer;color:#93c5fd;font-weight:600">Chrome / Edge / Brave / Arc (Chromium browsers)</summary>
        <ol style="padding-left:20px;margin-top:6px;color:#cbd5e1">
          <li>Install <a href="https://chromewebstore.google.com/detail/get-cookiestxt-locally/cclelndahbckbenkjhflpdbgdldlbecc" target="_blank" style="color:#60a5fa">Get cookies.txt LOCALLY</a> extension</li>
          <li>Go to <a href="https://www.youtube.com" target="_blank" style="color:#60a5fa">youtube.com</a> and make sure you are logged in</li>
          <li>Click the extension icon → Export → save or copy the content</li>
          <li>Upload the file or paste the content above</li>
        </ol>
      </details>
      <details style="margin-bottom:10px">
        <summary style="cursor:pointer;color:#93c5fd;font-weight:600">Firefox</summary>
        <ol style="padding-left:20px;margin-top:6px;color:#cbd5e1">
          <li>Install <a href="https://addons.mozilla.org/en-US/firefox/addon/cookies-txt/" target="_blank" style="color:#60a5fa">cookies.txt</a> add-on</li>
          <li>Go to <a href="https://www.youtube.com" target="_blank" style="color:#60a5fa">youtube.com</a> and make sure you are logged in</li>
          <li>Click the add-on → "Current Site" → save or copy the content</li>
          <li>Upload the file or paste the content above</li>
        </ol>
      </details>
      <details style="margin-bottom:10px">
        <summary style="cursor:pointer;color:#93c5fd;font-weight:600">Safari (macOS)</summary>
        <ol style="padding-left:20px;margin-top:6px;color:#cbd5e1">
          <li>Install yt-dlp locally: <code style="background:var(--badge-muted-bg);padding:2px 6px;border-radius:4px">brew install yt-dlp</code></li>
          <li>Run: <code style="background:var(--badge-muted-bg);padding:2px 6px;border-radius:4px">yt-dlp --cookies-from-browser safari --cookies cookies.txt --skip-download https://www.youtube.com</code></li>
          <li>Upload the generated <code>cookies.txt</code> file above</li>
        </ol>
      </details>
      <p class="src-meta" style="margin-top:12px;padding:8px 12px;background:var(--badge-muted-bg);border-radius:8px;line-height:1.6">
        <strong>Important:</strong> You must be <strong>logged in to YouTube</strong> in your browser before exporting cookies.
        Visitor cookies (not logged in) will cause "authentication required" and "captcha" errors.
        After exporting, click <strong>Test Now</strong> above to verify the cookies work.
        Cookies expire over time (usually weeks to months) — re-export when downloads start failing.
      </p>
      <p class="src-meta" style="margin-top:8px">For more details see the <a href="https://github.com/yt-dlp/yt-dlp/wiki/FAQ#how-do-i-pass-cookies-to-yt-dlp" target="_blank" style="color:#60a5fa">yt-dlp cookie guide</a>.</p>
    </div>
  </div>
</div>

<div id="tab-settings" class="tab-content">
  <h1 class="page-title">Settings</h1>
  <div class="card">
    <div class="card-header"><span class="card-title">Theme</span></div>
    <div class="form-row">
      <label>Design theme</label>
      <select id="cfg-design-theme" onchange="setDesignTheme(this.value)">
        <option value="youtube">YouTube 2026</option>
        <option value="classic">Classic (Obsidian Glass)</option>
      </select>
    </div>
    <p class="src-meta" style="margin-top:4px">Use the moon/sun button in the sidebar to toggle dark/light mode.</p>
  </div>
  <div class="card">
    <div class="card-header"><span class="card-title">Download Settings</span></div>
    <div class="form-row">
      <label>Download directory</label>
      <span class="src-meta" id="cfg-dldir" style="padding:7px 0">Loading…</span>
    </div>
    <div class="form-row">
      <label>Folder name</label>
      <select id="cfg-folder">
        <option value="channel">Channel name</option>
        <option value="date">Release date (yyyy-mm-dd)</option>
        <option value="channel_year">Channel / Year (yyyy)</option>
        <option value="channel_month">Channel / Month (yyyy-mm)</option>
        <option value="channel_day">Channel / Date (yyyy-mm-dd)</option>
      </select>
    </div>
    <div class="form-row">
      <label>File name</label>
      <select id="cfg-file">
        <option value="date_title">Date + Title (yyyy-mm-dd Title.ext)</option>
        <option value="title">Title only (Title.ext)</option>
      </select>
    </div>
    <div style="margin:10px 0;padding:12px;background:var(--bg-surface);border:1px solid var(--border);border-radius:10px">
      <div style="font-size:13px;font-weight:600;color:var(--text);margin-bottom:8px">Playlist overrides</div>
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer;margin-bottom:6px">
        <input type="checkbox" id="cfg-pl-folder" style="width:auto;margin:0" checked> Use playlist name as folder for playlist sources
      </label>
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer">
        <input type="checkbox" id="cfg-pl-file" style="width:auto;margin:0" checked> Use playlist index + title as filename for playlist sources
      </label>
    </div>
    <div class="form-row">
      <label>Video quality</label>
      <select id="cfg-format">
        <option value="bestvideo[ext=mp4]+bestaudio[ext=m4a]/bestvideo+bestaudio/best">Best (MP4 preferred)</option>
        <option value="bestvideo+bestaudio/best">Best (any format)</option>
        <option value="bestvideo[height<=1080]+bestaudio/best">Up to 1080p</option>
        <option value="bestvideo[height<=720]+bestaudio/best">Up to 720p</option>
        <option value="bestaudio/best">Audio only</option>
      </select>
    </div>
    <div class="form-row">
      <label>Max concurrent downloads</label>
      <select id="cfg-concurrent">
        <option value="1">1</option>
        <option value="2">2</option>
        <option value="3">3</option>
        <option value="5">5</option>
      </select>
    </div>
    <div class="form-row">
      <label>Download interval</label>
      <select id="cfg-interval">
        <option value="5">5 seconds</option>
        <option value="10">10 seconds</option>
        <option value="15">15 seconds</option>
        <option value="30">30 seconds</option>
        <option value="60">1 minute</option>
        <option value="120">2 minutes</option>
        <option value="300">5 minutes</option>
        <option value="600">10 minutes</option>
      </select>
    </div>
    <p class="src-meta" style="margin:0 0 10px 0">The gap between two yt-dlp runs. YouTube counts the requests of a session, and a burst of them is what gets the session limited — a longer interval means fewer videos per hour but a safer session.</p>
    <div class="form-row">
      <label>Max resume times</label>
      <select id="cfg-maxresume">
        <option value="1">1</option>
        <option value="2">2</option>
        <option value="3">3</option>
        <option value="5">5</option>
        <option value="10">10</option>
      </select>
    </div>
    <p class="src-meta" style="margin:0 0 10px 0">How often a download that was cut off continues on its own before it is given up. A task that continues goes to the front of the queue, so it does not wait behind everything that was queued after it — and it holds the download slot while it does.</p>
    <div class="form-row">
      <label>Max bot-check retries</label>
      <select id="cfg-maxbotcheck">
        <option value="1">1</option>
        <option value="2">2</option>
        <option value="3">3</option>
        <option value="5">5</option>
        <option value="10">10</option>
      </select>
    </div>
    <p class="src-meta" style="margin:0 0 10px 0">How often a task that YouTube refused as a bot is put back into the queue after the session has cooled down. The block lasts a few minutes and the video often goes through after it — but a session that is refused over and over gets worse, so the task is given up after this many tries.</p>
    <div class="form-row">
      <label>Stall timeout</label>
      <select id="cfg-stall">
        <option value="5">5 minutes</option>
        <option value="10">10 minutes</option>
        <option value="20">20 minutes</option>
        <option value="30">30 minutes</option>
        <option value="60">1 hour</option>
      </select>
    </div>
    <p class="src-meta" style="margin:0 0 10px 0">A download that fetches no new bytes for this long is cancelled and continues from what it already has on disk, instead of holding the download slot forever. A download that is merely slow is left alone.</p>
    <div style="margin:10px 0 8px 0;padding:12px;background:var(--bg-surface);border:1px solid var(--border);border-radius:10px">
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer;margin-bottom:8px">
        <input type="checkbox" id="cfg-adaptive" style="width:auto;margin:0" checked> Adaptive download interval (slow down when recent attempts fail often)
      </label>
      <div class="form-row" style="margin:0">
        <label>Failure window</label>
        <select id="cfg-adaptive-window">
          <option value="10">10 attempts</option>
          <option value="20">20 attempts</option>
          <option value="50">50 attempts</option>
          <option value="100">100 attempts</option>
        </select>
      </div>
      <p class="src-meta" style="margin:6px 0 0 0">The interval is multiplied by 2 when more than 5%% of the recent download attempts failed, and by 4 above 30%%. Rate limits, bot checks and stale cookies stay out of the window — they have their own pauses. The state lives in memory and starts fresh after a restart.</p>
    </div>
    <div class="form-row">
      <label>Default retention</label>
      <select id="cfg-retention">
        <option value="0">Keep forever</option>
        <option value="30">30 days</option>
        <option value="60">60 days</option>
        <option value="90">90 days</option>
        <option value="180">180 days</option>
        <option value="365">1 year</option>
      </select>
    </div>
    <p class="src-meta" style="margin:0 0 10px 0">Retention deletes downloaded media older than N days (by upload date). Pinned items are always preserved. Each source can override this default.</p>
    <div style="margin-top:12px">
      <button class="btn-primary" onclick="withLoading(this,saveConfig)">Save Settings</button>
      <span id="cfg-status" class="src-meta" style="margin-left:8px"></span>
    </div>
  </div>

  <div class="card">
    <div class="card-header"><span class="card-title">Media Server (Emby / Jellyfin)</span></div>
    <label style="display:flex;align-items:center;gap:8px;font-size:13px;color:var(--text);cursor:pointer;margin-bottom:10px">
      <input type="checkbox" id="cfg-series-enabled" style="width:auto;margin:0"> Organize downloads as TV series (Season folders + .nfo + thumbnails)
    </label>
    <div class="form-row">
      <label>Season granularity</label>
      <select id="cfg-series-granularity">
        <option value="year">Year — Season 2026 (recommended)</option>
        <option value="month">Month — Season 202612</option>
        <option value="week">Week — Season 202649</option>
        <option value="single">Single — Season 1</option>
      </select>
    </div>
    <div class="form-row">
      <label>Episode numbering</label>
      <select id="cfg-series-numbering">
        <option value="date">Date code — stable, never renumbers (recommended)</option>
        <option value="ascending">Ascending — oldest = E1</option>
        <option value="descending">Descending — newest = E1</option>
      </select>
    </div>
    <div class="form-row">
      <label>Series root folder</label>
      <input type="text" id="cfg-series-root" placeholder="Series" style="max-width:220px">
    </div>
    <div style="margin:10px 0;padding:12px;background:var(--bg-surface);border:1px solid var(--border);border-radius:10px">
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer;margin-bottom:6px">
        <input type="checkbox" id="cfg-series-nfo" style="width:auto;margin:0"> Write .nfo metadata (tvshow.nfo / episode .nfo)
      </label>
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer;margin-bottom:6px">
        <input type="checkbox" id="cfg-series-thumbs" style="width:auto;margin:0"> Download thumbnails (poster.jpg / &lt;episode&gt;-thumb.jpg)
      </label>
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;color:var(--text-secondary);cursor:pointer">
        <input type="checkbox" id="cfg-series-renumber" style="width:auto;margin:0"> Auto-renumber seasons on new downloads (descending only)
      </label>
    </div>
    <p class="src-meta" style="margin:0 0 6px 0">Episodes go to <span class="mono-sm">&lt;download dir&gt;/Series/&lt;series&gt;/Season …/</span> — point your Emby/Jellyfin TV library at that folder. Use the "Series" button on a source to migrate its existing downloads (moves files on disk, preview shown first).</p>
    <p class="src-meta" style="margin:0 0 6px 0;color:var(--danger-text)">Descending + auto-renumber renames episodes on every new download; media servers may briefly show duplicate entries until a rescan. Auto-renumber is off by default — new episodes then append after the highest number.</p>
    <p class="src-meta" style="margin:0">Month/Week granularity produces large season numbers (202612 / 202649); clients render them correctly but they sort oddly in "by episode" views.</p>
    <div style="margin-top:12px">
      <button class="btn-primary" onclick="withLoading(this,saveConfig)">Save Settings</button>
      <span id="cfg-series-status" class="src-meta" style="margin-left:8px"></span>
    </div>
  </div>

  <div class="card">
    <div class="card-header"><span class="card-title">About</span></div>
    <div class="about-meta" style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:6px">
      <span style="font-weight:600;font-size:16px;color:var(--text)">YtVault</span>
      <span id="about-version" class="mono-sm" style="background:var(--badge-muted-bg);border:1px solid var(--border);border-radius:6px;padding:2px 8px;font-family:monospace;font-size:12px;color:var(--text-secondary)">…</span>
    </div>
    <div class="src-meta" style="font-size:11px;margin-bottom:12px">commit <span id="about-commit" class="mono-sm" style="font-family:monospace">…</span></div>
    <div class="about-links" style="display:flex;flex-wrap:wrap;gap:8px;margin-bottom:12px">
      <a class="btn-sm btn-gray about-link" href="https://github.com/AC13139/ytvault" target="_blank" rel="noopener noreferrer" title="Star on GitHub" style="text-decoration:none;display:inline-flex;align-items:center;gap:6px">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"></polygon></svg>
        Star on GitHub
      </a>
      <a class="btn-sm btn-gray about-link" href="https://hub.docker.com/r/ac13139/ytvault" target="_blank" rel="noopener noreferrer" title="Pull on Docker Hub" style="text-decoration:none;display:inline-flex;align-items:center;gap:6px">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"></path><polyline points="3.27 6.96 12 12.01 20.73 6.96"></polyline><line x1="12" y1="22.08" x2="12" y2="12"></line></svg>
        Pull on Docker Hub
      </a>
      <a class="btn-sm btn-gray about-link" href="https://github.com/AC13139/ytvault/issues/new" target="_blank" rel="noopener noreferrer" title="Report an issue" style="text-decoration:none;display:inline-flex;align-items:center;gap:6px">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"></circle><line x1="12" y1="8" x2="12" y2="12"></line><line x1="12" y1="16" x2="12.01" y2="16"></line></svg>
        Report an issue
      </a>
      <a class="btn-sm btn-gray about-link" href="https://github.com/AC13139/ytvault/blob/main/LICENSE" target="_blank" rel="noopener noreferrer" title="GPL-3.0 License" style="text-decoration:none;display:inline-flex;align-items:center;gap:6px">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"></path><polyline points="14 2 14 8 20 8"></polyline></svg>
        GPL-3.0 License
      </a>
    </div>
    <div class="about-pull" style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
      <span class="src-meta" style="font-size:12px">Run the current release:</span>
      <code id="about-pull-cmd" class="mono-sm" style="background:var(--badge-muted-bg);border:1px solid var(--border);border-radius:6px;padding:3px 8px;font-family:monospace;font-size:12px;color:var(--text)">docker pull ac13139/ytvault:latest</code>
      <button id="about-copy-btn" class="btn-sm btn-gray" onclick="copyPullCmd(this)" title="Copy to clipboard">Copy</button>
    </div>
  </div>
</div>

</div>
<script>
function getThemeKey(){
  const design=localStorage.getItem('designTheme')||'youtube';
  const mode=localStorage.getItem('darkMode')==='light'?'light':'dark';
  return design+'-'+mode;
}
function applyTheme(){
  const key=getThemeKey();
  document.documentElement.dataset.theme=key;
  const isLight=key.endsWith('-light');
  const btn=document.getElementById('theme-btn');
  if(btn)btn.innerHTML=isLight?'&#9790; Dark':'&#9788; Light';
}
function toggleDarkLight(){
  const cur=localStorage.getItem('darkMode')==='light'?'light':'dark';
  localStorage.setItem('darkMode',cur==='dark'?'light':'dark');
  applyTheme();
}
function setDesignTheme(design){
  localStorage.setItem('designTheme',design);
  applyTheme();
}
function toggleSidebar(){
  const s=document.getElementById('sidebar');
  s.classList.toggle('collapsed');
  sessionStorage.setItem('sidebarCollapsed',s.classList.contains('collapsed')?'1':'');
}
function showTab(name){
  document.querySelectorAll('.tab-content').forEach(el=>el.classList.remove('active'));
  document.querySelectorAll('.nav-tab').forEach(el=>el.classList.remove('active'));
  const c=document.getElementById('tab-'+name),b=document.getElementById('tab-btn-'+name);
  if(c)c.classList.add('active');
  if(b)b.classList.add('active');
  location.hash=name;
  if(name==='settings'){loadConfig();loadAbout();}
}
async function loadAbout(){
  try{
    const res=await fetch('/api/v1/version');
    if(!res.ok)return;
    const d=await res.json();
    const version=d.version||'unknown';
    const commit=d.commit||'unknown';
    // Display version with v-prefix for semver, otherwise as-is (dev-xxx, beta-xxx)
    const display=(/^\d+\.\d+\.\d+/.test(version))?'v'+version:version;
    document.getElementById('about-version').textContent=display;
    document.getElementById('about-commit').textContent=commit;
    // Docker pull command: use version for tagged releases, "latest" for dev/beta
    const pullTag=(/^\d+\.\d+\.\d+/.test(version))?version:'latest';
    document.getElementById('about-pull-cmd').textContent='docker pull ac13139/ytvault:'+pullTag;
  }catch(e){/* leave placeholders */}
}
function copyPullCmd(btn){
  const txt=document.getElementById('about-pull-cmd').textContent;
  const orig=btn.textContent;
  const restore=()=>{btn.textContent=orig;};
  const ok=()=>{btn.textContent='Copied';setTimeout(restore,1500);};
  if(navigator.clipboard&&navigator.clipboard.writeText){
    navigator.clipboard.writeText(txt).then(ok).catch(()=>{
      const ta=document.createElement('textarea');ta.value=txt;document.body.appendChild(ta);ta.select();try{document.execCommand('copy');ok();}catch(_){restore();}ta.remove();
    });
  }else{
    const ta=document.createElement('textarea');ta.value=txt;document.body.appendChild(ta);ta.select();try{document.execCommand('copy');ok();}catch(_){restore();}ta.remove();
  }
}
function toast(msg,type){
  const d=document.createElement('div');
  d.className='toast-msg toast-'+(type||'ok');
  d.textContent=msg;
  document.getElementById('toast').appendChild(d);
  setTimeout(()=>d.remove(),4000);
}
async function withLoading(btn,fn){
  const orig=btn.textContent;
  btn.disabled=true;btn.style.opacity='0.6';btn.textContent=orig+'…';
  try{await fn();}finally{btn.disabled=false;btn.style.opacity='';btn.textContent=orig;}
}
function onKindChange(kind){
  const isMulti=(kind==='channel'||kind==='playlist');
  document.getElementById('add-dateafter-wrap').style.display=isMulti?'':'none';
  const sw=document.getElementById('new-sched-wrap');
  if(sw)sw.style.display=isMulti?'':'none';
  // Show collection dropdown for videos only
  const cw=document.getElementById('collection-wrap');
  if(cw)cw.style.display=(kind==='video')?'':'none';
  if(kind!=='video'){
    const cs=document.getElementById('collection-select');
    if(cs)cs.value='';
    const nw=document.getElementById('new-collection-wrap');
    if(nw)nw.style.display='none';
  }
  const badge=document.getElementById('detected-kind');
  if(badge){
    badge.textContent=kind;
    badge.className='badge badge-'+(kind==='video'?'pending':kind==='channel'?'queued':'succeeded');
  }
}
function onCollectionChange(){
  const v=document.getElementById('collection-select').value;
  document.getElementById('new-collection-wrap').style.display=(v==='__new__')?'':'none';
}
function autoDetectKind(){
  const url=document.getElementById('url').value.trim().toLowerCase();
  const kind=document.getElementById('kind');
  if(url.includes('/playlist')||url.includes('list='))kind.value='playlist';
  else if(url.includes('/@')||url.includes('/channel/')||url.includes('/c/')||url.includes('/user/'))kind.value='channel';
  else kind.value='video';
  onKindChange(kind.value);
}
async function searchYT(){
  const q=document.getElementById('search-q').value.trim();
  if(!q){toast('Enter search keywords','info');return;}
  const tbody=document.getElementById('search-tbody');
  const wrap=document.getElementById('search-results');
  // Show skeleton loaders
  wrap.style.display='';
  tbody.innerHTML='';
  for(let i=0;i<5;i++){
    tbody.innerHTML+='<div class="skeleton-row"><div class="skeleton skeleton-thumb"></div><div style="flex:1;display:flex;flex-direction:column;gap:8px"><div class="skeleton skeleton-text w60"></div><div class="skeleton skeleton-text w30"></div></div><div class="skeleton skeleton-text w20" style="width:60px;height:28px"></div></div>';
  }
  const res=await fetch('/api/v1/youtube/search?q='+encodeURIComponent(q));
  const data=await res.json();
  tbody.innerHTML='';
  if(!res.ok){toast('Search failed: '+(data.error?.message||''),'err');wrap.style.display='none';return;}
  if(!data.results||data.results.length===0){
    tbody.innerHTML='<div class="empty-state"><div class="empty-text">No results found</div></div>';
    return;
  }
  data.results.forEach(r=>{
    const dur=r.duration>0?(Math.floor(r.duration/60)+'m'+(r.duration%%60)+'s'):'—';
    // Build the row with DOM APIs rather than innerHTML: the title and
    // channel come from YouTube, so they are attacker-controlled. Setting
    // textContent never parses markup.
    const d=document.createElement('div');
    d.className='media-row';
    const thumb=document.createElement('div');
    thumb.className='thumb-wrap';
    const img=document.createElement('img');
    img.src='https://img.youtube.com/vi/'+encodeURIComponent(r.id)+'/mqdefault.jpg';
    img.loading='lazy';
    img.alt='';
    img.addEventListener('error',()=>{img.style.display='none';});
    thumb.appendChild(img);
    const info=document.createElement('div');
    info.className='media-info';
    const title=document.createElement('span');
    title.className='m-title';
    title.textContent=r.title||'';
    title.title=r.title||'';
    const sub=document.createElement('span');
    sub.className='m-sub';
    sub.textContent=(r.channel||'—')+' · '+dur;
    info.appendChild(title);
    info.appendChild(sub);
    const btn=document.createElement('button');
    btn.className='btn-sm btn-blue';
    btn.textContent='Select';
    btn.addEventListener('click',()=>selectResult(r.url));
    d.appendChild(thumb);
    d.appendChild(info);
    d.appendChild(btn);
    tbody.appendChild(d);
  });
}
function copyPath(el){
  const fp=el.dataset.filepath;
  if(!fp)return;
  navigator.clipboard.writeText(fp).then(()=>toast('Path copied','ok')).catch(()=>{
    const ta=document.createElement('textarea');ta.value=fp;document.body.appendChild(ta);ta.select();document.execCommand('copy');ta.remove();
    toast('Path copied','ok');
  });
}
function copyText(text){
  navigator.clipboard.writeText(text).then(()=>toast('Copied','ok')).catch(()=>{
    const ta=document.createElement('textarea');ta.value=text;document.body.appendChild(ta);ta.select();document.execCommand('copy');ta.remove();
    toast('Copied','ok');
  });
}
function selectResult(url){
  document.getElementById('url').value=url;
  autoDetectKind();
  toast('URL selected — review options and click Add Source','ok');
}
async function submitForm(){
  const kind=document.getElementById('kind').value;
  const url=document.getElementById('url').value.trim();
  const dateAfterEl=document.getElementById('add-dateafter');
  const dateAfter=(kind!=='video'&&dateAfterEl)?dateAfterEl.value:'';
  const st=document.getElementById('add-status');
  if(!url){st.textContent='Please enter a URL';st.style.color='#fca5a5';return;}
  // Collection support: include collectionId/collectionName for videos
  const colSel=document.getElementById('collection-select');
  const collectionId=(kind==='video'&&colSel)?colSel.value:'';
  const collectionName=(collectionId==='__new__')?(document.getElementById('new-collection-name').value.trim()):'';
  if(collectionId==='__new__'&&!collectionName){st.textContent='Please enter a collection name';st.style.color='#fca5a5';return;}
  st.textContent=collectionId?'Adding to collection…':'Adding...';st.style.color='#94a3b8';
  try{
    const autoDownload=document.getElementById('auto-download').checked;
    const body={kind,url,autoDownload};
    if(dateAfter)body.dateAfter=dateAfter;
    if(collectionId)body.collectionId=collectionId;
    if(collectionName)body.collectionName=collectionName;
    const res=await fetch('/api/v1/sources',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
    const data=await res.json();
    if(res.ok){
      // Auto-start the initial index task
      if(data.task?.id){
        await fetch('/api/v1/tasks/'+data.task.id+'/start',{method:'POST'}).catch(()=>{});
      }
      // Set retention and create schedule if enabled (channel/playlist only)
      if(kind!=='video'&&data.source?.id){
        const retEl=document.getElementById('new-retention');
        const retDays=retEl?parseInt(retEl.value):0;
        if(retDays!==0){
          await fetch('/api/v1/sources/'+data.source.id+'/retention',{
            method:'PUT',headers:{'Content-Type':'application/json'},
            body:JSON.stringify({retentionDays:retDays})
          }).catch(()=>{});
        }
        const schedEnabled=document.getElementById('new-sched-enabled');
        if(schedEnabled&&schedEnabled.checked){
          const interval=parseInt(document.getElementById('new-sched-interval').value)||24;
          await fetch('/api/v1/sources/'+data.source.id+'/schedule',{
            method:'POST',headers:{'Content-Type':'application/json'},
            body:JSON.stringify({intervalHours:interval,enabled:true,autoDownload:true,dateAfter:dateAfter})
          }).catch(()=>{});
        }
      }
      toast('Source added — indexing now…','ok');
      setTimeout(()=>{location.hash='sources';location.reload();},400);
    }else{
      const m=data.error?.message||JSON.stringify(data);
      st.textContent=m;st.style.color='#fca5a5';
      toast('Failed: '+m,'err');
    }
  }catch(e){st.textContent='Network error';st.style.color='#fca5a5';toast('Network error','err');}
}
async function reindexSource(sourceId,dateAfter){
  try{
    const body=dateAfter?{dateAfter}:{};
    const res=await fetch('/api/v1/sources/'+sourceId+'/reindex',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
    const data=await res.json();
    if(res.ok||res.status===202){
      toast(dateAfter?'Reindexing ('+dateAfter+')…':'Reindexing…','ok');
      setTimeout(()=>location.reload(),300);
    }else{
      toast('Scan failed: '+(data.error?.message||JSON.stringify(data)),'err');
    }
  }catch(e){toast('Network error','err');}
}
async function startTask(id){
  try{
    const res=await fetch('/api/v1/tasks/'+id+'/start',{method:'POST'});
    const data=await res.json();
    if(res.ok||res.status===202){
      toast('Task started','ok');
      setTimeout(()=>location.reload(),300);
    }else{
      toast('Failed: '+(data.error?.message||JSON.stringify(data)),'err');
    }
  }catch(e){toast('Network error','err');}
}
async function toggleSchedule(sourceId,enabled){
  const iv=document.getElementById('sched-iv-'+sourceId);
  const da=document.getElementById('sched-da-'+sourceId);
  const ad=document.getElementById('sched-ad-'+sourceId);
  const body={intervalHours:parseInt(iv?.value||24),enabled:enabled,autoDownload:ad?.checked||false,dateAfter:da?.value||''};
  const res=await fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
  if(res.ok){toast(enabled?'Schedule started':'Schedule paused','ok');setTimeout(()=>location.reload(),300);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function autoSaveSchedule(sourceId){
  const iv=document.getElementById('sched-iv-'+sourceId);
  const da=document.getElementById('sched-da-'+sourceId);
  const ad=document.getElementById('sched-ad-'+sourceId);
  const body={intervalHours:parseInt(iv?.value||24),enabled:true,autoDownload:ad?.checked||false,dateAfter:da?.value||''};
  const res=await fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
  if(res.ok){toast('Schedule updated','ok');}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function saveSchedule(sourceId){
  const iv=document.getElementById('sched-iv-'+sourceId);
  const da=document.getElementById('sched-da-'+sourceId);
  const ad=document.getElementById('sched-ad-'+sourceId);
  const body={intervalHours:parseInt(iv?.value||24),enabled:true,autoDownload:ad?.checked||false,dateAfter:da?.value||''};
  const res=await fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
  if(res.ok){toast('Schedule saved','ok');setTimeout(()=>location.reload(),300);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function setSchedule(sourceId){
  const iv=document.getElementById('sched-interval-'+sourceId);
  const ad=document.getElementById('sched-autodl-'+sourceId);
  const da=document.getElementById('sched-dateafter-'+sourceId);
  const body={intervalHours:parseInt(iv.value),enabled:true,autoDownload:ad.checked,dateAfter:da?da.value:''};
  try{
    const res=await fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
    const data=await res.json();
    if(res.ok){
      toast('Schedule set: every '+data.schedule.intervalHours+'h','ok');
      setTimeout(()=>location.reload(),300);
    }else{
      toast('Failed: '+(data.error?.message||JSON.stringify(data)),'err');
    }
  }catch(e){toast('Network error','err');}
}
function removeSchedule(btn,sourceId){
  if(btn.dataset.confirm!=='1'){
    btn.dataset.confirm='1';
    btn.textContent='Confirm?';
    btn.className='btn-sm btn-red';
    setTimeout(()=>{
      if(btn.dataset.confirm==='1'){
        btn.dataset.confirm='0';
        btn.textContent='Remove';
        btn.className='btn-sm btn-orange';
      }
    },3000);
    return;
  }
  btn.disabled=true;btn.textContent='Removing...';
  fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'DELETE'}).then(res=>{
    if(res.ok||res.status===204){
      toast('Schedule removed','ok');
      setTimeout(()=>location.reload(),300);
    }else{
      res.json().then(d=>toast('Error: '+(d.error?.message||JSON.stringify(d)),'err'));
      btn.disabled=false;btn.textContent='Remove';btn.dataset.confirm='0';
    }
  }).catch(e=>{toast('Network error','err');btn.disabled=false;});
}
function cmpText(a,b){
  return String(a||'').localeCompare(String(b||''),undefined,{numeric:true,sensitivity:'base'});
}
// cmpNumber orders two numbers, but keeps 0 ("we do not know this value")
// at the end of the list whichever way the sort runs. A media item with no
// download time is not the oldest download, it is an unknown one.
function cmpNumber(a,b,asc){
  if((a===0)!==(b===0))return a===0?1:-1;
  if(a!==b)return asc?a-b:b-a;
  return 0;
}
function filterMedia(sourceId){
  sessionStorage.setItem('mediaFilter',sourceId);
  applyMediaFilters();
}
function filterMediaStatus(status){
  sessionStorage.setItem('mediaStatusFilter',status);
  applyMediaFilters();
}
let mediaSearchTimer=null;
function searchMedia(q){
  sessionStorage.setItem('mediaSearch',q||'');
  clearTimeout(mediaSearchTimer);
  mediaSearchTimer=setTimeout(applyMediaFilters,150);
}
function sortMedia(mode){
  sessionStorage.setItem('mediaSort',mode||'downloaded-desc');
  applyMediaSort();
}
function mediaSortCmp(mode){
  return (a,b)=>{
    const ta=a.dataset.title||'',tb=b.dataset.title||'';
    if(mode==='title-asc')return cmpText(ta,tb);
    if(mode==='title-desc')return cmpText(tb,ta);
    if(mode==='uploaded-asc'||mode==='uploaded-desc'){
      const c=cmpNumber(+(a.dataset.uploaded||0),+(b.dataset.uploaded||0),mode==='uploaded-asc');
      if(c!==0)return c;
      return cmpText(ta,tb);
    }
    if(mode==='duration-asc'||mode==='duration-desc'){
      const c=cmpNumber(+(a.dataset.duration||0),+(b.dataset.duration||0),mode==='duration-asc');
      if(c!==0)return c;
      return cmpText(ta,tb);
    }
    const c=cmpNumber(+(a.dataset.downloaded||0),+(b.dataset.downloaded||0),mode==='downloaded-asc');
    if(c!==0)return c;
    return cmpText(ta,tb);
  };
}
function currentMediaMatch(){
  const src=sessionStorage.getItem('mediaFilter')||'';
  const st=sessionStorage.getItem('mediaStatusFilter')||'';
  const q=(sessionStorage.getItem('mediaSearch')||'').trim().toLowerCase();
  return el=>{
    if(el.dataset.source===undefined)return true; // the "no media yet" placeholder
    return (src===''||el.dataset.source===src)&&(st===''||el.dataset.status===st)&&
           (q===''||(el.dataset.title||'').toLowerCase().indexOf(q)>=0);
  };
}
function updateMediaCount(){
  const match=currentMediaMatch();
  let total=0,shown=0;
  document.querySelectorAll('#media-tbody .media-row[data-source]').forEach(el=>{
    total++;
    if(match(el))shown++;
  });
  const title=document.getElementById('media-card-title');
  if(title)title.textContent='Media Items ('+shown+')';
  const none=document.getElementById('media-no-match');
  if(none)none.style.display=(total>0&&shown===0)?'':'none';
}
function applyMediaFilters(){
  const match=currentMediaMatch();
  if(window.pagers&&window.pagers['media-tbody']){
    window.pagers['media-tbody'].setFilter(match);
  }else{
    document.querySelectorAll('#media-tbody [data-source]').forEach(el=>{
      el.style.display=match(el)?'':'none';
    });
  }
  updateMediaCount();
}
function applyMediaSort(){
  const pager=window.pagers&&window.pagers['media-tbody'];
  if(!pager)return;
  pager.sortBy(mediaSortCmp(sessionStorage.getItem('mediaSort')||'downloaded-desc'));
}
function filterSources(kind){
  sessionStorage.setItem('sourceKindFilter',kind||'');
  applySourceFilters();
}
function sortSources(mode){
  sessionStorage.setItem('sourceSort',mode||'created-desc');
  applySourceFilters();
}
function sourceSortCmp(mode){
  return (a,b)=>{
    const ta=a.dataset.title||'',tb=b.dataset.title||'';
    if(mode==='title-asc')return cmpText(ta,tb);
    if(mode==='title-desc')return cmpText(tb,ta);
    const c=cmpNumber(+(a.dataset.created||0),+(b.dataset.created||0),mode==='created-asc');
    if(c!==0)return c;
    return cmpText(ta,tb);
  };
}
function applySourceFilters(){
  const pager=window.pagers&&window.pagers['sources-list'];
  if(!pager)return;
  const kind=sessionStorage.getItem('sourceKindFilter')||'';
  let total=0,shown=0;
  pager.setFilter(el=>{
    if(el.dataset.kind===undefined)return true; // the "no sources yet" placeholder
    total++;
    const ok=kind===''||el.dataset.kind===kind;
    if(ok)shown++;
    return ok;
  });
  pager.sortBy(sourceSortCmp(sessionStorage.getItem('sourceSort')||'created-desc'));
  const none=document.getElementById('sources-no-match');
  if(none)none.style.display=(total>0&&shown===0)?'':'none';
}
function updateTaskTitle(){
  const title=document.getElementById('task-card-title');
  if(!title)return;
  const st=sessionStorage.getItem('taskStatusFilter')||'';
  let shown=0;
  document.querySelectorAll('#tasks-tbody tr[data-status]').forEach(tr=>{
    if(st===''||tr.dataset.status===st)shown++;
  });
  if(st===''&&taskQueueTotal>=0)shown=taskQueueTotal;
  title.textContent='Tasks ('+shown+')';
}
function filterTaskStatus(status){
  sessionStorage.setItem('taskStatusFilter',status);
  if(window.pagers&&window.pagers['tasks-tbody']){
    window.pagers['tasks-tbody'].setFilter(tr=>tr.dataset.status===undefined||status===''||tr.dataset.status===status);
  }else{
    document.querySelectorAll('#tasks-tbody tr[data-status]').forEach(tr=>{
      tr.style.display=(status===''||tr.dataset.status===status)?'':'none';
    });
  }
  updateTaskTitle();
}
function sortTasks(mode){
  sessionStorage.setItem('taskSort',mode||'created-desc');
  applyTaskSort();
}
function taskSortCmp(mode){
  return (a,b)=>{
    // The empty-state row is not a task and carries no stamp.
    if(a.dataset.created===undefined||b.dataset.created===undefined)return 0;
    const ta=a.dataset.title||'',tb=b.dataset.title||'';
    if(mode==='title-asc')return cmpText(ta,tb);
    if(mode==='title-desc')return cmpText(tb,ta);
    if(mode==='updated-asc'||mode==='updated-desc'){
      const c=cmpNumber(+(a.dataset.updated||0),+(b.dataset.updated||0),mode==='updated-asc');
      if(c!==0)return c;
      return cmpText(ta,tb);
    }
    const c=cmpNumber(+(a.dataset.created||0),+(b.dataset.created||0),mode==='created-asc');
    if(c!==0)return c;
    return cmpText(ta,tb);
  };
}
function applyTaskSort(){
  const pager=window.pagers&&window.pagers['tasks-tbody'];
  if(!pager)return;
  pager.sortBy(taskSortCmp(sessionStorage.getItem('taskSort')||'created-desc'));
}
// The queue counts down to the moment the next queued download may start.
// The download interval and a rate-limit cooldown are what hold it back
// (Issue #28), so a queue that looks stuck can say how long it waits.
let taskQueueTotal=-1;
function fmtCountdown(sec){
  sec=Math.max(0,Math.floor(sec));
  if(sec<60)return sec+'s';
  const m=Math.floor(sec/60),s=sec%%60;
  if(m<60)return m+'m'+String(s).padStart(2,'0')+'s';
  return Math.floor(m/60)+'h'+String(m%%60).padStart(2,'0')+'m';
}
function renderTaskQueue(){
  const note=document.getElementById('task-queue-note');
  if(!note||!document.getElementById('task-card-title'))return;
  updateTaskTitle();
  const queued=+(note.dataset.queued||0);
  const running=+(note.dataset.running||0);
  const target=+(note.dataset.nextStart||0);
  const paused=+(note.dataset.pausedUntil||0);
  const reason=note.dataset.pauseReason||'';
  const now=Math.floor(Date.now()/1000);
  if(paused>now){
    // The session cannot be talked to right now: nothing is downloaded
    // until it cools down, so the queue says that instead of promising a
    // start. The reason differs: a limit clears by itself, invalid
    // cookies need a new export.
    if(reason==='cookie_invalid'){
      note.textContent=' - the account cookies are no longer valid, the tasks that need them wait for a new export';
    }else if(reason==='bot_check'){
      note.textContent=' - YouTube refused this session as a bot, the queue is paused for '+fmtCountdown(paused-now);
    }else{
      note.textContent=' - YouTube limited this session, the queue is paused for '+fmtCountdown(paused-now);
    }
  }else if(reason==='cookie_invalid'){
    note.textContent=' - the account cookies are no longer valid, the tasks that need them wait for a new export';
  }else if(queued>0&&running===0&&target>0){
    const left=target-now;
    note.textContent=left>0?' - next queued task will start in '+fmtCountdown(left):' - next queued task is starting now';
  }else{
    note.textContent='';
  }
}
async function refreshTaskQueue(){
  try{
    const res=await fetch('/api/v1/tasks/queue');
    if(!res.ok)return;
    const d=await res.json();
    taskQueueTotal=(typeof d.total==='number')?d.total:-1;
    const note=document.getElementById('task-queue-note');
    if(note){
      note.dataset.queued=d.queuedDownloads||0;
      note.dataset.running=d.runningDownloads||0;
      note.dataset.nextStart=d.nextStartAt?Math.floor(new Date(d.nextStartAt).getTime()/1000):0;
      note.dataset.pausedUntil=d.rateLimitedUntil?Math.floor(new Date(d.rateLimitedUntil).getTime()/1000):0;
      note.dataset.pauseReason=d.pauseReason||'';
      if(d.pausedUntil){
        note.dataset.pausedUntil=Math.floor(new Date(d.pausedUntil).getTime()/1000);
      }
    }
    renderTaskQueue();
  }catch(e){}
}
function viewMedia(sourceId){
  showTab('media');
  const f=document.getElementById('media-filter');
  if(f){f.value=sourceId;filterMedia(sourceId);}
}
async function cleanupFiltered(){
  const filter=sessionStorage.getItem('mediaFilter')||'';
  if(!filter){toast('Select a source filter first','info');return;}
  await cleanupSource(filter);
}
async function togglePin(mediaId,el){
  const res=await fetch('/api/v1/media/'+mediaId+'/pin',{method:'POST'});
  if(res.ok){
    const data=await res.json();
    el.textContent=data.pinned?'★':'☆';
    el.style.color=data.pinned?'#fbbf24':'#4b5563';
    el.title=data.pinned?'Unpin':'Pin (protect from cleanup)';
  }
}
async function cleanupSource(sourceId){
  const prev=await fetch('/api/v1/sources/'+sourceId+'/cleanup-preview').then(r=>r.json());
  if(prev.eligible===0){toast('Nothing to clean up'+(prev.retentionDays===0?' (no retention policy)':''),'info');return;}
  if(!confirm('Remove '+prev.eligible+' item(s) older than '+prev.retentionDays+' days? ('+prev.pinned+' pinned preserved)'))return;
  const res=await fetch('/api/v1/sources/'+sourceId+'/cleanup',{method:'POST'});
  const data=await res.json();
  toast('Removed '+(data.removed||0)+' item(s)','ok');
  setTimeout(()=>location.reload(),400);
}
async function downloadMedia(mediaId){
  const res=await fetch('/api/v1/media/'+mediaId+'/download',{method:'POST'});
  if(res.ok||res.status===202){toast('Download started','ok');setTimeout(()=>location.reload(),400);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function downloadAll(){
  const pager=window.pagers&&window.pagers['media-tbody'];
  const rows=pager?pager.visibleRows():Array.from(document.querySelectorAll('#media-tbody .media-row')).filter(r=>r.style.display!=='none');
  const ids=rows
    .filter(r=>r.dataset.status==='pending'||r.dataset.status==='failed'||r.dataset.status==='missing')
    .map(r=>r.dataset.mediaId)
    .filter(Boolean);
  if(ids.length===0){toast('No pending, missing, or failed media in the current view','info');return;}
  // A large batch is what gets a YouTube session limited (Issue #28) — so it is confirmed.
  if(ids.length>20&&!confirm('Queue the downloads of '+ids.length+' visible media item(s)? A large batch can get the YouTube session rate-limited.'))return;
  const res=await fetch('/api/v1/media/download-all-pending',{
    method:'POST',
    headers:{'Content-Type':'application/json'},
    body:JSON.stringify({ids})
  });
  const data=await res.json();
  if(res.ok||res.status===202){
    toast('Started '+(data.started||0)+' of '+(data.total||0)+' download(s)','ok');
    if(data.total>0)setTimeout(()=>location.reload(),1000);
  }else{toast('Failed: '+(data.error?.message||''),'err');}
}
async function retryTask(taskId){
  const res=await fetch('/api/v1/tasks/'+taskId+'/retry',{method:'POST'});
  if(res.ok||res.status===202){toast('Retrying…','ok');setTimeout(()=>location.reload(),400);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function resumeTask(taskId){
  const res=await fetch('/api/v1/tasks/'+taskId+'/resume',{method:'POST'});
  if(res.ok||res.status===202){toast('Queued to resume…','ok');setTimeout(()=>location.reload(),400);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function cancelTask(taskId){
  const res=await fetch('/api/v1/tasks/'+taskId+'/cancel',{method:'POST'});
  if(res.ok){toast('Stopping task…','ok');setTimeout(()=>location.reload(),1000);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function retryMedia(mediaId){
  const res=await fetch('/api/v1/media/'+mediaId+'/retry',{method:'POST'});
  if(res.ok||res.status===202){toast('Retrying download…','ok');setTimeout(()=>location.reload(),400);}
  else{const d=await res.json();toast('Retry failed: '+(d.error?.message||''),'err');}
}
function dismissMedia(btn,mediaId){
  if(btn.dataset.confirm!=='1'){
    btn.dataset.confirm='1';btn.textContent='Confirm?';btn.className='btn-sm btn-red';
    setTimeout(()=>{if(btn.dataset.confirm==='1'){btn.dataset.confirm='0';btn.textContent='Remove';btn.className='btn-sm btn-orange';}},3000);
    return;
  }
  btn.disabled=true;btn.textContent='Removing…';
  fetch('/api/v1/media/'+mediaId,{method:'DELETE'}).then(res=>{
    if(res.ok||res.status===204){
      const row=btn.closest('.media-row')||btn.closest('tr');
      if(row)row.remove();
      const pager=window.pagers&&window.pagers['media-tbody'];
      if(pager)pager.refresh();
      updateMediaCount();
      toast('Removed','ok');
    }
    else{btn.disabled=false;btn.textContent='Remove';btn.className='btn-sm btn-orange';btn.dataset.confirm='0';toast('Failed','err');}
  }).catch(()=>{btn.disabled=false;});
}
function deleteSource(btn,sourceId){
  if(btn.dataset.confirm!=='1'){
    btn.dataset.confirm='1';btn.textContent='Confirm?';btn.className='btn-sm btn-red';
    setTimeout(()=>{if(btn.dataset.confirm==='1'){btn.dataset.confirm='0';btn.textContent='Remove';btn.className='btn-sm btn-orange';}},3000);
    return;
  }
  btn.disabled=true;btn.textContent='Removing…';
  fetch('/api/v1/sources/'+sourceId,{method:'DELETE'}).then(res=>{
    if(res.ok||res.status===204){toast('Source removed','ok');setTimeout(()=>location.reload(),300);}
    else{res.json().then(d=>toast('Error: '+(d.error?.message||''),'err'));btn.disabled=false;btn.textContent='Remove';btn.dataset.confirm='0';}
  }).catch(()=>{toast('Network error','err');btn.disabled=false;});
}
function dismissTask(btn,taskId){
  if(btn.dataset.confirm!=='1'){
    btn.dataset.confirm='1';btn.textContent='Confirm?';btn.className='btn-sm btn-red';
    setTimeout(()=>{if(btn.dataset.confirm==='1'){btn.dataset.confirm='0';btn.textContent='Remove';btn.className='btn-sm btn-orange';}},3000);
    return;
  }
  btn.disabled=true;btn.textContent='Removing…';
  fetch('/api/v1/tasks/'+taskId,{method:'DELETE'}).then(res=>{
    if(res.ok||res.status===204){
      const row=btn.closest('.media-row')||btn.closest('tr');
      if(row)row.remove();
      const pager=window.pagers&&window.pagers['tasks-tbody'];
      if(pager)pager.refresh();
      taskQueueTotal=document.querySelectorAll('#tasks-tbody tr[data-status]').length;
      updateTaskTitle();
      toast('Removed','ok');
    }
    else{btn.disabled=false;btn.textContent='Remove';btn.className='btn-sm btn-orange';btn.dataset.confirm='0';toast('Failed','err');}
  }).catch(()=>{btn.disabled=false;});
}
async function fetchPoster(sourceId){
  try{
    const res=await fetch('/api/v1/sources/'+sourceId+'/fetch-poster',{method:'POST'});
    if(res.ok){const data=await res.json();toast('Poster updated','ok');setTimeout(()=>location.reload(),400);}
    else{const data=await res.json().catch(()=>({}));toast('Poster: '+(data.error?.message||'not found'),'err');}
  }catch(e){toast('Network error','err');}
}
async function setRetention(sourceId,value){
  const days=parseInt(value);
  const res=await fetch('/api/v1/sources/'+sourceId+'/retention',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify({retentionDays:days})});
  if(res.ok){
    const label=days===0?'default':days===-1?'keep forever':days+' days';
    toast('Retention set: '+label,'ok');
  }else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
async function quickSchedule(sourceId){
  const body={intervalHours:24,enabled:true,autoDownload:true,dateAfter:''};
  const res=await fetch('/api/v1/sources/'+sourceId+'/schedule',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
  if(res.ok){toast('Scheduled: every 24h with auto-download','ok');setTimeout(()=>location.reload(),300);}
  else{const d=await res.json();toast('Failed: '+(d.error?.message||''),'err');}
}
function visibleTaskIds(statuses){
  const pager=window.pagers&&window.pagers['tasks-tbody'];
  const rows=pager?pager.visibleRows():Array.from(document.querySelectorAll('#tasks-tbody tr[data-task-id]')).filter(r=>r.style.display!=='none');
  return rows
    .filter(r=>r.dataset.taskId&&statuses.indexOf(r.dataset.status)>=0)
    .map(r=>r.dataset.taskId);
}
async function stopRunningTasks(){
  const ids=visibleTaskIds(['running','queued']);
  if(ids.length===0){toast('No visible running tasks to stop','info');return;}
  const res=await fetch('/api/v1/tasks/stop-all',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids})});
  const data=await res.json();
  toast('Stopped '+(data.stopped||0)+' task(s)','ok');
  setTimeout(()=>location.reload(),1000);
}
async function retryAllFailed(){
  const ids=visibleTaskIds(['failed']);
  if(ids.length===0){toast('No visible failed tasks to retry','info');return;}
  const res=await fetch('/api/v1/tasks/retry-failed',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids})});
  const data=await res.json();
  toast('Retried '+(data.retried||0)+' task(s)','ok');
  if(data.retried>0)setTimeout(()=>location.reload(),400);
}
async function clearCompletedTasks(){
  const ids=visibleTaskIds(['succeeded','failed']);
  if(ids.length===0){toast('No visible completed tasks to clear','info');return;}
  const res=await fetch('/api/v1/tasks',{method:'DELETE',headers:{'Content-Type':'application/json'},body:JSON.stringify({ids})});
  const data=await res.json();
  toast('Cleared '+(data.removed||0)+' completed task(s)','ok');
  setTimeout(()=>location.reload(),300);
}
async function validateCookies(){
  const btn=document.getElementById('ck-test-btn');
  const res_el=document.getElementById('ck-test-result');
  btn.disabled=true;btn.textContent='Testing...';res_el.textContent='';
  try{
    const res=await fetch('/api/v1/cookies/validate',{method:'POST'});
    const data=await res.json();
    if(data.failed){
      // The check could not be made: that is not a verdict about the
      // cookies (Issue #91).
      res_el.textContent='Check failed: '+(data.message||'unknown');res_el.style.color='#fcd34d';
      toast('The check could not be made — it does not say the cookies are invalid','err');
    }else if(data.stale){
      res_el.textContent='Expired: '+(data.message||'unknown');res_el.style.color='#fca5a5';
      toast('Cookies are no longer valid','err');
    }else if(data.valid){
      res_el.textContent='Valid!';res_el.style.color='#86efac';
      toast('Cookies are valid','ok');
    }else{
      res_el.textContent='Invalid: '+(data.message||'unknown');res_el.style.color='#fca5a5';
      toast('Cookies invalid','err');
    }
    setTimeout(()=>location.reload(),2000);
  }catch(e){res_el.textContent='Network error';res_el.style.color='#fca5a5';}
  btn.disabled=false;btn.textContent='Test Now';
}
async function assumeCookiesValid(){
  const btn=document.getElementById('ck-assume-btn');
  btn.disabled=true;
  try{
    const res=await fetch('/api/v1/cookies/assume-valid',{method:'POST'});
    const data=await res.json();
    if(res.ok){
      toast(data.message||'The tasks that wait for cookies will run again','ok');
      setTimeout(()=>location.reload(),800);
    }else{
      toast('Failed: '+(data.error?.message||'unknown'),'err');
    }
  }catch(e){toast('Network error','err');}
  btn.disabled=false;
}
async function uploadCookies(){
  const fileInput=document.getElementById('ck-file');
  const paste=document.getElementById('ck-paste').value.trim();
  const st=document.getElementById('ck-upload-status');
  let body,ct;
  if(fileInput.files.length>0){
    body=new FormData();body.append('file',fileInput.files[0]);ct=undefined;
  }else if(paste){
    body=paste;ct='text/plain';
  }else{
    st.textContent='Choose a file or paste content';st.style.color='#fca5a5';return;
  }
  st.textContent='Uploading...';st.style.color='#94a3b8';
  try{
    const opts={method:'POST',body};
    if(ct)opts.headers={'Content-Type':ct};
    const res=await fetch('/api/v1/cookies',opts);
    const data=await res.json();
    if(res.ok){
      if(data.warning){toast(data.warning,'err');setTimeout(()=>location.reload(),3000);}
      else{toast('Cookies saved — validating…','ok');
      fetch('/api/v1/cookies/validate',{method:'POST'}).then(r=>r.json()).then(d=>{
        if(d.valid)toast('Cookies are valid!','ok');
        else if(d.failed)toast('The check could not be made — it does not say the cookies are invalid','err');
        else toast('Cookies may be expired: '+(d.message||''),'err');
      }).catch(()=>{});
      setTimeout(()=>location.reload(),2000);}
    }else{
      st.textContent=data.error?.message||'Upload failed';st.style.color='#fca5a5';
      toast('Failed: '+(data.error?.message||'unknown'),'err');
    }
  }catch(e){st.textContent='Network error';st.style.color='#fca5a5';toast('Network error','err');}
}
function deleteCookies(btn){
  if(btn.dataset.confirm!=='1'){
    btn.dataset.confirm='1';btn.textContent='Confirm?';btn.className='btn-sm btn-red';
    setTimeout(()=>{if(btn.dataset.confirm==='1'){btn.dataset.confirm='0';btn.textContent='Delete Cookies';btn.className='btn-sm btn-orange';}},3000);
    return;
  }
  fetch('/api/v1/cookies',{method:'DELETE'}).then(res=>{
    if(res.ok||res.status===204){toast('Cookies deleted','ok');setTimeout(()=>location.reload(),300);}
    else{toast('Delete failed','err');}
  }).catch(()=>toast('Network error','err'));
}
function initPager(tbodyId,pagerId,defaultSize){
  const tbody=document.getElementById(tbodyId);
  const pager=document.getElementById(pagerId);
  if(!tbody||!pager)return;
  const sizes=[5,10,20,50,100];
  const sizeKey='pagerSize:'+tbodyId;
  const pageKey='pagerPage:'+tbodyId;
  let size=defaultSize||20;
  let savedPage=0;
  try{
    const ss=parseInt(sessionStorage.getItem(sizeKey)||'',10);
    if(sizes.indexOf(ss)>=0)size=ss;
    const sp=parseInt(sessionStorage.getItem(pageKey)||'',10);
    if(sp>0)savedPage=sp;
  }catch(e){}
  let page=savedPage;
  let ready=false;
  const tag=tbody.tagName==='TBODY'?'tr':':scope > *';
  function allRows(){return Array.from(tbody.querySelectorAll(tag));}
  function persist(){
    if(!ready)return;
    try{
      sessionStorage.setItem(sizeKey,String(size));
      sessionStorage.setItem(pageKey,String(page));
    }catch(e){}
  }
  function render(){
    const rows=allRows();
    const visibleRows=rows.filter(r=>!r.dataset.hidden);
    const total=visibleRows.length;
    const pages=Math.max(1,Math.ceil(total/size));
    if(page>=pages)page=pages-1;
    if(page<0)page=0;
    let vi=0;
    rows.forEach(r=>{
      if(r.dataset.hidden==='1'){r.style.display='none';return;}
      if(vi>=page*size&&vi<(page+1)*size){r.style.display='';}
      else{r.style.display='none';}
      vi++;
    });
    pager.innerHTML='<button onclick="pagers[\''+tbodyId+'\'].prev()">Prev</button>'+
      '<span>Page '+(page+1)+' of '+pages+'</span>'+
      '<button onclick="pagers[\''+tbodyId+'\'].next()">Next</button>'+
      '<select onchange="pagers[\''+tbodyId+'\'].setSize(+this.value)">'+
      sizes.map(n=>'<option value="'+n+'"'+(n===size?' selected':'')+'>'+n+'</option>').join('')+
      '</select>';
    pager.querySelector('button').disabled=(page===0);
    pager.querySelectorAll('button')[1].disabled=(page>=pages-1);
    persist();
  }
  const api={
    prev(){if(page>0){page--;render();}},
    next(){page++;render();},
    setSize(n){size=n;page=0;render();},
    refresh(){render();},
    restorePage(){ready=true;page=savedPage;render();},
    visibleRows(){
      return allRows().filter(r=>!r.dataset.hidden).slice(page*size,(page+1)*size);
    },
    setFilter(fn){allRows().forEach(r=>{r.dataset.hidden=fn(r)?'':'1';});page=0;render();},
    sortBy(cmp){
      const rows=allRows();
      rows.sort(cmp);
      const frag=document.createDocumentFragment();
      rows.forEach(r=>frag.appendChild(r));
      tbody.appendChild(frag);
      page=0;render();
    }
  };
  if(!window.pagers)window.pagers={};
  window.pagers[tbodyId]=api;
  render();
  return api;
}
let cfgSeriesBase=null;
async function loadConfig(){
  try{
    // Restore design theme selector
    const dt=document.getElementById('cfg-design-theme');
    if(dt)dt.value=localStorage.getItem('designTheme')||'youtube';
    const res=await fetch('/api/v1/config');
    const data=await res.json();
    document.getElementById('cfg-dldir').textContent=data.downloadDir||'—';
    const c=data.config||{};
    const setSelect=(id,val)=>{
      const el=document.getElementById(id);if(!el)return;
      for(let i=0;i<el.options.length;i++){if(el.options[i].value===val){el.selectedIndex=i;return;}}
      // A value that is not one of the presets (set through the API) stays
      // visible instead of silently falling back to the first option.
      const opt=document.createElement('option');
      opt.value=val;opt.textContent=(id==='cfg-interval')?val+' seconds':val;
      el.appendChild(opt);el.selectedIndex=el.options.length-1;
    };
    setSelect('cfg-folder',c.folderFormat||'channel');
    setSelect('cfg-file',c.fileFormat||'date_title');
    setSelect('cfg-format',c.videoFormat||'');
    setSelect('cfg-concurrent',String(c.maxConcurrent||1));
    setSelect('cfg-interval',String(c.downloadIntervalSeconds||5));
    setSelect('cfg-maxresume',String(c.maxResumeTimes||3));
    setSelect('cfg-maxbotcheck',String(c.maxBotCheckRetries||3));
    setSelect('cfg-stall',String(c.stallTimeoutMinutes||10));
    setSelect('cfg-adaptive-window',String(c.adaptiveWindowSize||20));
    document.getElementById('cfg-adaptive').checked=c.adaptiveInterval!==false;
    setSelect('cfg-retention',String(c.defaultRetentionDays||0));
    document.getElementById('cfg-pl-folder').checked=c.playlistFolderOverride!==false;
    document.getElementById('cfg-pl-file').checked=c.playlistFileOverride!==false;
    const s=c.series||{};
    cfgSeriesBase=s;
    document.getElementById('cfg-series-enabled').checked=!!s.enabled;
    setSelect('cfg-series-granularity',s.seasonGranularity||'year');
    setSelect('cfg-series-numbering',s.episodeNumbering||'date');
    document.getElementById('cfg-series-root').value=s.rootFolder||'Series';
    document.getElementById('cfg-series-nfo').checked=s.writeNfo!==false;
    document.getElementById('cfg-series-thumbs').checked=s.writeThumbnails!==false;
    document.getElementById('cfg-series-renumber').checked=!!s.renumberOnDownload;
  }catch(e){}
}
function seriesConfigBody(){
  return Object.assign({},cfgSeriesBase||{},{
    enabled:document.getElementById('cfg-series-enabled').checked,
    seasonGranularity:document.getElementById('cfg-series-granularity').value,
    episodeNumbering:document.getElementById('cfg-series-numbering').value,
    rootFolder:(document.getElementById('cfg-series-root').value||'Series').trim(),
    writeNfo:document.getElementById('cfg-series-nfo').checked,
    writeThumbnails:document.getElementById('cfg-series-thumbs').checked,
    renumberOnDownload:document.getElementById('cfg-series-renumber').checked
  });
}
async function saveConfig(){
  const body={
    folderFormat:document.getElementById('cfg-folder').value,
    fileFormat:document.getElementById('cfg-file').value,
    playlistFolderOverride:document.getElementById('cfg-pl-folder').checked,
    playlistFileOverride:document.getElementById('cfg-pl-file').checked,
    videoFormat:document.getElementById('cfg-format').value,
    maxConcurrent:parseInt(document.getElementById('cfg-concurrent').value)||1,
    downloadIntervalSeconds:parseInt(document.getElementById('cfg-interval').value)||5,
    maxResumeTimes:parseInt(document.getElementById('cfg-maxresume').value)||3,
    maxBotCheckRetries:parseInt(document.getElementById('cfg-maxbotcheck').value)||3,
    stallTimeoutMinutes:parseInt(document.getElementById('cfg-stall').value)||10,
    adaptiveInterval:document.getElementById('cfg-adaptive').checked,
    adaptiveWindowSize:parseInt(document.getElementById('cfg-adaptive-window').value)||20,
    defaultRetentionDays:parseInt(document.getElementById('cfg-retention').value)||0,
    series:seriesConfigBody()
  };
  const res=await fetch('/api/v1/config',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
  if(res.ok){toast('Settings saved','ok');}else{toast('Failed to save','err');}
}
async function reorganizeSource(sourceId){
  try{
    const q=sourceId?('?sourceId='+encodeURIComponent(sourceId)):'';
    const res=await fetch('/api/v1/media/reorganize/preview'+q);
    const d=await res.json();
    const list=(d.previews||[]).filter(p=>p.enabled);
    if(!list.length){toast('Series organization is disabled — enable it in Settings first','err');return;}
    let line='Series migration preview:\n';
    let total=0;
    list.forEach(p=>{
      total+=p.wouldMove;
      line+='\n"'+p.seriesTitle+'": move '+p.wouldMove+', already organized '+p.alreadyOrganized+
        ', no date yet '+p.missingDates+(p.skippedActive?', skipped '+p.skippedActive:'');
      (p.episodes||[]).slice(0,5).forEach(e=>{line+='\n  '+e;});
      if((p.episodes||[]).length>5)line+='\n  …';
    });
    line+='\n\nThis MOVES '+total+' file(s) on disk under the Series folder. Start migration now?';
    if(!confirm(line))return;
    const r2=await fetch('/api/v1/media/reorganize',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sourceId:sourceId||'',dryRun:false})});
    if(r2.ok){toast('Reorganize task started — see Tasks','ok');showTab('tasks');}
    else{const e2=await r2.json().catch(()=>({}));toast(e2.message||e2.error||'Failed to start','err');}
  }catch(e){toast('Preview failed','err');}
}
window.onload=function(){
  // Restore theme
  applyTheme();
  if(sessionStorage.getItem('sidebarCollapsed')==='1')document.getElementById('sidebar').classList.add('collapsed');
  const h=location.hash.slice(1);
  showTab(['new','sources','media','tasks','schedules','cookies','settings'].includes(h)?h:'sources');
  // Restore scroll position after reload
  const sy=sessionStorage.getItem('scrollY');
  if(sy){window.scrollTo(0,parseInt(sy));sessionStorage.removeItem('scrollY');}
  // Auto-validate cookies if not recently tested
  fetch('/api/v1/cookies/status').then(r=>r.json()).then(d=>{
    if(d.exists&&!d.valid&&!d.validatedAt){
      fetch('/api/v1/cookies/validate',{method:'POST'}).catch(()=>{});
    }
  }).catch(()=>{});
  // Init proximal awareness states
  (function(){
    const river=document.getElementById('activity-river');
    if(river){
      const rows=document.querySelectorAll('#tasks-tbody tr[data-status]');
      let running=0,failed=0;
      rows.forEach(r=>{if(r.dataset.status==='running')running++;if(r.dataset.status==='failed')failed++;});
      if(running>0&&failed>0)river.className='activity-river flowing has-errors';
      else if(running>0)river.className='activity-river flowing';
      else if(failed>0)river.className='activity-river has-errors';
      else river.className='activity-river idle';
    }
    const mp=document.getElementById('nav-media-pulse');
    const tp=document.getElementById('nav-tasks-pulse');
    const dlMedia=document.querySelectorAll('.media-row[data-status="downloading"]').length;
    const failMedia=document.querySelectorAll('.media-row[data-status="failed"]').length;
    if(mp){if(dlMedia>0)mp.className='nav-pulse active';else if(failMedia>0)mp.className='nav-pulse attention';else mp.className='nav-pulse settled';}
    const runTasks=document.querySelectorAll('#tasks-tbody tr[data-status="running"]').length;
    const failTasks=document.querySelectorAll('#tasks-tbody tr[data-status="failed"]').length;
    if(tp){if(runTasks>0)tp.className='nav-pulse active';else if(failTasks>0)tp.className='nav-pulse attention';else tp.className='nav-pulse settled';}
  })();
  // Init pagers
  initPager('sources-list','pager-sources',20);
  initPager('media-tbody','pager-media',20);
  initPager('tasks-tbody','pager-tasks',20);
  initPager('schedules-tbody','pager-schedules',20);
  // Restore filters
  const mf=sessionStorage.getItem('mediaFilter');
  if(mf){const el=document.getElementById('media-filter');if(el){el.value=mf;}}
  const msf=sessionStorage.getItem('mediaStatusFilter');
  if(msf){const el=document.getElementById('media-status-filter');if(el){el.value=msf;}}
  const mq=sessionStorage.getItem('mediaSearch');
  if(mq){const el=document.getElementById('media-search');if(el){el.value=mq;}}
  const mso=sessionStorage.getItem('mediaSort');
  if(mso){const el=document.getElementById('media-sort');if(el){el.value=mso;}}
  applyMediaFilters();
  applyMediaSort();
  const skf=sessionStorage.getItem('sourceKindFilter');
  if(skf){const el=document.getElementById('source-kind-filter');if(el){el.value=skf;}}
  const sso=sessionStorage.getItem('sourceSort');
  if(sso){const el=document.getElementById('source-sort');if(el){el.value=sso;}}
  applySourceFilters();
  const tsf=sessionStorage.getItem('taskStatusFilter');
  if(tsf){const el=document.getElementById('task-status-filter');if(el){el.value=tsf;filterTaskStatus(tsf);}}
  const tso=sessionStorage.getItem('taskSort');
  if(tso){const el=document.getElementById('task-sort');if(el){el.value=tso;}}
  applyTaskSort();
  // Restore the page only after the saved filters and sorts are applied:
  // those reset a pager to page 1, and an action that reloads the list
  // should leave the user on the page they were working on.
  Object.keys(window.pagers||{}).forEach(id=>{
    const p=window.pagers[id];
    if(p&&p.restorePage)p.restorePage();
  });
  renderTaskQueue();
  setInterval(renderTaskQueue,1000);
  %s
};
window.onbeforeunload=function(){sessionStorage.setItem('scrollY',window.scrollY);};
</script>
</body></html>`

	addDateAfterOpts := buildDateAfterOptions("")

	// Build collection options for the "Add to" dropdown
	collections := a.store.ListCollections()
	var collectionOpts strings.Builder
	for _, c := range collections {
		collectionOpts.WriteString(fmt.Sprintf(
			`<option value="%s">%s</option>`,
			html.EscapeString(c.ID), html.EscapeString(c.Title),
		))
	}

	// Cookie status for nav badge and cookies tab
	ckExists, ckSize, ckMtime, ckStatus, ckClass, ckHasLogin := a.cookieStatusForUI()
	// Status dot for sidebar: ok=green, warn/pending=amber, failed=red
	dotClass := "err"
	if ckClass == "badge-succeeded" {
		dotClass = "ok"
	} else if ckClass == "badge-pending" {
		dotClass = "warn"
	}
	// Warn if cookies exist but lack login tokens
	if ckExists && !ckHasLogin {
		dotClass = "warn"
	}
	ckNavBadge := fmt.Sprintf(`<span class="status-dot %s" title="%s"></span>`, dotClass, html.EscapeString(ckStatus))
	ckPathDisplay := html.EscapeString(a.cookiesPath)
	ckStatusBadge := fmt.Sprintf(`<span class="badge %s">%s</span>`, ckClass, html.EscapeString(ckStatus))
	// Login cookie warning banner
	ckLoginWarning := ""
	if ckExists && !ckHasLogin {
		ckLoginWarning = `<div style="background:#78350f;border:1px solid #d97706;border-radius:8px;padding:10px 14px;margin-bottom:14px;font-size:13px;color:#fde68a">` +
			`<strong>&#9888; Not logged in</strong> — These cookies are from an anonymous YouTube session (no SID, __Secure-1PSID, etc.). ` +
			`Many features (age-restricted videos, private playlists, higher rate limits) require login cookies. ` +
			`<strong>Log in to YouTube in your browser first</strong>, then re-export cookies.</div>`
	}
	if !ckExists {
		ckSize = "—"
		ckMtime = "—"
	}

	_, _ = w.Write([]byte(fmt.Sprintf(page,
		len(sources), len(allMedia), len(tasks), len(schedules), // sidebar counts
		ckNavBadge,                                 // cookies badge in sidebar
		addDateAfterOpts,                           // add-source date filter options
		collectionOpts.String(),                    // collection dropdown options
		len(sources), strings.Join(sourceRows, ""), // sources tab: title, rows
		len(allMedia), mediaFilterOptions, strings.Join(mediaRows, ""), // media tab
		len(tasks), nextStartUnix, queuedDownloads, runningDownloads, pausedUntilUnix, html.EscapeString(pauseReason), strings.Join(taskRows, ""), // tasks tab
		len(schedules), strings.Join(schedRows, ""), // schedules tab
		ckLoginWarning,                                                     // cookies tab: login warning banner
		ckStatusBadge, ckPathDisplay, ckSize, ckMtime, a.cookieCheckNote(), // cookies tab: status, path, size, mtime, last check
		autoRefreshJS, // auto-refresh if running tasks
	)))
}
