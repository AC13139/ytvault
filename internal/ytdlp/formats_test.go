package ytdlp

import "testing"

// TestFormatSelector: the retry after a "Requested format is not
// available" picks the formats the video does have. The case that matters
// most is a video with video-only streams and no audio-only stream: it
// defeats every selector that asks for an audio stream.
func TestFormatSelector(t *testing.T) {
	storyboard := formatInfo{FormatID: "sb2", Ext: "mhtml", VCodec: "none", ACodec: "none", Protocol: "mhtml"}
	cases := []struct {
		name    string
		formats []formatInfo
		want    string
	}{
		{
			name: "separate streams",
			formats: []formatInfo{
				{FormatID: "137", Ext: "mp4", VCodec: "avc1.640028", ACodec: "none", Height: 1080, TBR: 4000},
				{FormatID: "136", Ext: "mp4", VCodec: "avc1.4d401f", ACodec: "none", Height: 720, TBR: 2000},
				{FormatID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a.40.2", ABR: 128},
				{FormatID: "251", Ext: "webm", VCodec: "vp9", ACodec: "none", Height: 2160, TBR: 9000},
			},
			want: "137+140",
		},
		{
			name: "mp4 is preferred over a higher webm",
			formats: []formatInfo{
				{FormatID: "137", Ext: "mp4", VCodec: "avc1.640028", ACodec: "none", Height: 1080},
				{FormatID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a.40.2", ABR: 128},
				{FormatID: "248", Ext: "webm", VCodec: "vp9", ACodec: "none", Height: 2160},
			},
			want: "137+140",
		},
		{
			name: "the highest resolution wins inside one container",
			formats: []formatInfo{
				{FormatID: "136", Ext: "mp4", VCodec: "avc1.4d401f", ACodec: "none", Height: 720},
				{FormatID: "137", Ext: "mp4", VCodec: "avc1.640028", ACodec: "none", Height: 1080},
				{FormatID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a.40.2", ABR: 128},
			},
			want: "137+140",
		},
		{
			name: "a video without an audio stream is downloaded as the video it has",
			formats: []formatInfo{
				{FormatID: "137", Ext: "mp4", VCodec: "avc1.640028", ACodec: "none", Height: 1080},
				{FormatID: "136", Ext: "mp4", VCodec: "avc1.4d401f", ACodec: "none", Height: 720},
			},
			want: "137",
		},
		{
			name: "a muxed format is used when there is no separate one",
			formats: []formatInfo{
				{FormatID: "18", Ext: "mp4", VCodec: "avc1.42001E", ACodec: "mp4a.40.2", Height: 360},
				{FormatID: "22", Ext: "mp4", VCodec: "avc1.64001F", ACodec: "mp4a.40.2", Height: 720},
			},
			want: "22",
		},
		{
			name: "a video without a video stream is downloaded as the audio it has",
			formats: []formatInfo{
				{FormatID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a.40.2", ABR: 128},
				{FormatID: "251", Ext: "webm", VCodec: "none", ACodec: "opus", ABR: 160},
			},
			want: "140",
		},
		{
			name: "storyboards are not a format to download",
			formats: []formatInfo{
				storyboard,
				{FormatID: "137", Ext: "mp4", VCodec: "avc1.640028", ACodec: "none", Height: 1080},
			},
			want: "137",
		},
		{
			name:    "a video with no formats at all",
			formats: []formatInfo{storyboard},
			want:    "",
		},
		{
			name:    "an empty list",
			formats: nil,
			want:    "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := formatSelector(c.formats); got != c.want {
				t.Fatalf("formatSelector = %q, want %q", got, c.want)
			}
		})
	}
}
