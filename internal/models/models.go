package models

import "time"

type SourceKind string

const (
	SourceKindChannel    SourceKind = "channel"
	SourceKindPlaylist   SourceKind = "playlist"
	SourceKindVideo      SourceKind = "video"
	SourceKindCollection SourceKind = "collection"
)

type SourceStatus string

const (
	SourceStatusActive SourceStatus = "active"
	SourceStatusPaused SourceStatus = "paused"
)

type Source struct {
	ID                 string          `json:"id"`
	Kind               SourceKind      `json:"kind"`
	URL                string          `json:"url"`
	InputURL           string          `json:"inputUrl,omitempty"`
	Title              string          `json:"title"`
	Locator            string          `json:"locator,omitempty"`
	Host               string          `json:"host,omitempty"`
	PathKind           string          `json:"pathKind,omitempty"`
	PathLabel          string          `json:"pathLabel,omitempty"`
	IntakeStage        string          `json:"intakeStage,omitempty"`
	NextAction         string          `json:"nextAction,omitempty"`
	ValidationSummary  string          `json:"validationSummary,omitempty"`
	PrototypeReadiness string          `json:"prototypeReadiness,omitempty"`
	RetentionDays      int             `json:"retentionDays,omitempty"` // 0 = keep forever
	PosterPath         string          `json:"posterPath,omitempty"`    // local file path to poster image
	PosterURL          string          `json:"posterUrl,omitempty"`     // original remote URL
	Series             *SeriesOverride `json:"series,omitempty"`        // per-source series override; nil = inherit global
	SeriesTitle        string          `json:"seriesTitle,omitempty"`   // frozen series display name (set on first layout)
	SeriesDir          string          `json:"seriesDir,omitempty"`     // frozen series directory name (set on first layout)
	Status             SourceStatus    `json:"status"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
}

// SeriesSettings holds the global series-organization defaults (Config.Series).
// All fields are omitempty so old state.json files load unchanged; zero values
// are defensively defaulted in store.GetConfig.
type SeriesSettings struct {
	Enabled            bool   `json:"enabled"`
	SeasonGranularity  string `json:"seasonGranularity,omitempty"` // year|month|week|single
	EpisodeNumbering   string `json:"episodeNumbering,omitempty"`  // date|ascending|descending
	RootFolder         string `json:"rootFolder,omitempty"`        // relative to download dir, default "Series"
	WriteNFO           bool   `json:"writeNfo,omitempty"`
	WriteThumbnails    bool   `json:"writeThumbnails,omitempty"`
	EpisodeFileFormat  string `json:"episodeFileFormat,omitempty"`  // default models.DefaultEpisodeFileFormat
	RenumberOnDownload bool   `json:"renumberOnDownload,omitempty"` // descending only; default false
}

// SeriesOverride is a per-source override of the global series settings.
// nil fields inherit the global value.
type SeriesOverride struct {
	Enabled           *bool   `json:"enabled,omitempty"`
	SeasonGranularity *string `json:"seasonGranularity,omitempty"`
	EpisodeNumbering  *string `json:"episodeNumbering,omitempty"`
}

// DefaultEpisodeFileFormat is the episode file naming template. Tokens:
// {{title}} {{season}} {{episode}} {{date}} {{id}}.
const DefaultEpisodeFileFormat = "{{date}} - {{title}} S{{season}}E{{episode}}"

// MediaLayout carries the series layout fields written back to a MediaItem
// after a download or reorganize finalizes its files on disk.
type MediaLayout struct {
	FilePath      string
	ThumbnailPath string
	NFOPath       string
	SeasonKey     string // "2026" / "202612" / "202649" / "1" / "Specials"
	SeasonNumber  int    // 2026 / 202612 / 202649 / 1 / 0 (Specials)
	EpisodeNumber int
	EpisodeTitle  string
}

type TaskStatus string

const (
	TaskStatusQueued    TaskStatus = "queued"
	TaskStatusRunning   TaskStatus = "running"
	TaskStatusSucceeded TaskStatus = "succeeded"
	TaskStatusFailed    TaskStatus = "failed"
)

type Task struct {
	ID           string     `json:"id"`
	Type         string     `json:"type"`
	EntityType   string     `json:"entityType"`
	EntityID     string     `json:"entityId"`
	Status       TaskStatus `json:"status"`
	AutoDownload bool       `json:"autoDownload,omitempty"` // if true, worker auto-downloads after index
	DateAfter    string     `json:"dateAfter,omitempty"`    // yt-dlp --dateafter value, e.g. "now-30days"
	DryRun       bool       `json:"dryRun,omitempty"`       // reorganize tasks: preview only, no disk changes
	Result       string     `json:"result,omitempty"`       // compact JSON summary set on completion
	ErrorCode    string     `json:"errorCode,omitempty"`
	ErrorMessage string     `json:"errorMessage,omitempty"`
	// Resume asks the worker to continue from the bytes an earlier attempt
	// already fetched, instead of downloading the video from the start
	// (Issue #64).
	Resume bool `json:"resume,omitempty"`
	// ResumeAttempts counts the automatic resumes of this task: it is one
	// when the task becomes a candidate for one, and one more when that
	// attempt starts running. A task whose count is over the limit stops
	// and waits for a person (Issue #64, #68).
	ResumeAttempts int `json:"resumeAttempts,omitempty"`
	// AutoResume marks a task that is queued to continue on its own. The
	// count is raised when the attempt starts running, so that the
	// attempt is only spent when it really runs (Issue #68).
	AutoResume bool `json:"autoResume,omitempty"`
	// PartialBytes is the number of bytes the last attempt of this
	// download left on disk. A task with bytes can be continued
	// (Issue #64).
	PartialBytes int64 `json:"partialBytes,omitempty"`
	// DeferReason says why the task was postponed: the session was
	// refused, and the queue waits for it to cool down before the task is
	// tried again (Issue #75, #76).
	DeferReason string `json:"deferReason,omitempty"`
	// RetryAfter is the moment the postponed task is tried again. It is
	// empty when the task waits for something a person has to do, such
	// as exporting new cookies (Issue #75, #76).
	RetryAfter *time.Time `json:"retryAfter,omitempty"`
	// DeferAttempts counts the postponements of this task. The task is
	// given up on once the count is over the limit, so that it does not
	// talk to YouTube for ever (Issue #76).
	DeferAttempts int `json:"deferAttempts,omitempty"`
	// DeferredAt is the moment the task was postponed the last time. It
	// is what the queue compares the cookies against: a task that waits
	// for new cookies goes on when they were exported after this moment
	// (Issue #91).
	//
	// It is zero for tasks that were stored before this field existed;
	// their UpdatedAt says when they were postponed.
	DeferredAt time.Time `json:"deferredAt,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	// UpdatedAt is the moment the status last changed. It is zero for
	// tasks that were stored before this field existed.
	UpdatedAt   time.Time  `json:"updatedAt"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

type MediaItemStatus string

const (
	MediaItemStatusPending     MediaItemStatus = "pending"
	MediaItemStatusDownloading MediaItemStatus = "downloading"
	MediaItemStatusDone        MediaItemStatus = "done"
	MediaItemStatusFailed      MediaItemStatus = "failed"
	MediaItemStatusMissing     MediaItemStatus = "missing"
)

type MediaItem struct {
	ID            string          `json:"id"`
	SourceID      string          `json:"sourceId"`
	VideoID       string          `json:"videoId"`
	Title         string          `json:"title"`
	Channel       string          `json:"channel,omitempty"` // channel/uploader name
	URL           string          `json:"url"`
	Duration      int             `json:"duration,omitempty"`
	PlaylistIndex int             `json:"playlistIndex,omitempty"` // 1-based index within playlist
	UploadDate    *time.Time      `json:"uploadDate,omitempty"`    // YouTube upload date (nil = unknown)
	Pinned        bool            `json:"pinned,omitempty"`        // pinned items are never auto-cleaned
	Status        MediaItemStatus `json:"status"`
	FilePath      string          `json:"filePath,omitempty"`
	FileSize      int64           `json:"fileSize,omitempty"` // bytes
	SeriesRoot    string          `json:"seriesRoot,omitempty"`
	SeasonKey     string          `json:"seasonKey,omitempty"`    // "2026"/"202612"/"202649"/"1"/"Specials"
	SeasonNumber  int             `json:"seasonNumber,omitempty"` // 0 = Specials
	EpisodeNumber int             `json:"episodeNumber,omitempty"`
	EpisodeTitle  string          `json:"episodeTitle,omitempty"`
	Description   string          `json:"description,omitempty"`   // → NFO <plot>
	ThumbnailPath string          `json:"thumbnailPath,omitempty"` // <name>-thumb.jpg
	NFOPath       string          `json:"nfoPath,omitempty"`       // <name>.nfo
	ErrorMsg      string          `json:"errorMessage,omitempty"`
	ErrorCode     string          `json:"errorCode,omitempty"` // what kind of failure it was
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// Schedule defines a recurring re-index (and optional auto-download) for a source.
type Schedule struct {
	SourceID      string     `json:"sourceId"`
	IntervalHours int        `json:"intervalHours"` // 1, 6, 12, 24, 168
	Enabled       bool       `json:"enabled"`
	AutoDownload  bool       `json:"autoDownload"`        // if true, new videos are downloaded automatically
	DateAfter     string     `json:"dateAfter,omitempty"` // yt-dlp --dateafter value, e.g. "now-30days"
	LastRunAt     *time.Time `json:"lastRunAt,omitempty"`
	NextRunAt     time.Time  `json:"nextRunAt"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// Config stores user-configurable settings with sensible defaults.
type Config struct {
	FolderFormat           string `json:"folderFormat,omitempty"`           // folder naming preset key
	FileFormat             string `json:"fileFormat,omitempty"`             // file naming preset key
	PlaylistFolderOverride bool   `json:"playlistFolderOverride,omitempty"` // use playlist name as folder for playlist sources
	PlaylistFileOverride   bool   `json:"playlistFileOverride,omitempty"`   // use playlist index+title for playlist sources
	FilenameTemplate       string `json:"filenameTemplate,omitempty"`       // resolved yt-dlp output template
	PlaylistTemplate       string `json:"playlistTemplate,omitempty"`       // resolved template for playlist sources
	VideoFormat            string `json:"videoFormat,omitempty"`            // yt-dlp -f value
	MaxConcurrent          int    `json:"maxConcurrent,omitempty"`          // max parallel downloads
	DefaultRetentionDays   int    `json:"defaultRetentionDays,omitempty"`   // global default, 0 = keep forever
	// DownloadIntervalSeconds is the minimum gap between two yt-dlp runs,
	// in seconds. 0 means "not set" and falls back to the default.
	DownloadIntervalSeconds int `json:"downloadIntervalSeconds,omitempty"`
	// MaxResumeTimes is how often a download that was cut off continues
	// on its own before it is given up. 0 means "not set" and falls back
	// to the default (Issue #68).
	MaxResumeTimes int `json:"maxResumeTimes,omitempty"`
	// MaxBotCheckRetries is how often a task is postponed after YouTube
	// refused the session before it is given up. 0 means "not set" and
	// falls back to the default (Issue #76).
	MaxBotCheckRetries int `json:"maxBotCheckRetries,omitempty"`
	// StallTimeoutMinutes is how long a download may go without fetching
	// any new bytes before the watchdog cancels it so that it continues
	// from what it already has (Issue #77). 0 means "not set" and falls
	// back to the default.
	StallTimeoutMinutes int `json:"stallTimeoutMinutes,omitempty"`
	// AdaptiveInterval stretches the download interval when the recent
	// attempts fail often. nil means "not set", which is on: the setting
	// is off only when it was turned off (Issue #78).
	AdaptiveInterval *bool `json:"adaptiveInterval,omitempty"`
	// AdaptiveWindowSize is how many recent download attempts the failure
	// rate is measured over. 0 means "not set" and falls back to the
	// default (Issue #78).
	AdaptiveWindowSize int             `json:"adaptiveWindowSize,omitempty"`
	Series             *SeriesSettings `json:"series,omitempty"` // global series defaults; nil = disabled
}

type State struct {
	Sources    []Source    `json:"sources"`
	Tasks      []Task      `json:"tasks"`
	MediaItems []MediaItem `json:"mediaItems"`
	Schedules  []Schedule  `json:"schedules"`
	Config     *Config     `json:"config,omitempty"`
}
