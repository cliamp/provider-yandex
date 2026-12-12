package provider

import (
	"context"
	"time"

	"github.com/cliamp/provider-yandex/playlist"
)

// Searcher is implemented by providers that support searching for tracks.
type Searcher interface {
	SearchTracks(ctx context.Context, query string, limit int) ([]playlist.Track, error)
}

// PlaybackReporter is implemented by providers that accept now-playing and
// playback-completion reports for tracks they originated.
type PlaybackReporter interface {
	CanReportPlayback(track playlist.Track) bool
	// ReportNowPlaying and ReportScrobble return the failure so the caller can
	// record it; reporting is best-effort and never blocks playback.
	ReportNowPlaying(track playlist.Track, position time.Duration, canSeek bool) error
	ReportScrobble(track playlist.Track, elapsed, duration time.Duration, canSeek bool) error
}

// TrackFavoriter is implemented by providers that keep a favorite state for
// tracks on their own service, such as liked or starred songs. The local
// favorites store stays the source of truth. The UI copies each change to the
// provider that owns the track.
type TrackFavoriter interface {
	// CanFavoriteTrack reports whether track belongs to this provider. It must
	// not do I/O because the UI calls it on the Update goroutine.
	CanFavoriteTrack(track playlist.Track) bool
	// SetTrackFavorite sets or clears the favorite state of track on the
	// provider's service.
	SetTrackFavorite(ctx context.Context, track playlist.Track, favorite bool) error
}

// Closer is implemented by providers that hold resources (sessions,
// connections) that should be released on shutdown.
type Closer interface {
	Close()
}
