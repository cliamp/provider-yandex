package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cliamp/provider-yandex/playlist"
	"github.com/cliamp/provider-yandex/provider"
	cliamp "github.com/cliamp/provider-yandex/sdk"
)

var (
	_ playlist.Provider         = (*Provider)(nil)
	_ provider.Searcher         = (*Provider)(nil)
	_ provider.PlaybackReporter = (*Provider)(nil)
	_ provider.TrackFavoriter   = (*Provider)(nil)
)

// TrackURIPrefix is the custom URI scheme for Yandex Music tracks. Track
// paths are URIs; the player resolves them to fresh signed stream URLs at
// play time (see ResolveSource).
const TrackURIPrefix = "yandex:track:"

// pluginTrackPrefix is the path the player stores for a resolved track.
// Tracks appended to the live queue must use it so playback goes through
// provider.resolve.
const pluginTrackPrefix = "plugin://yandex/"

const (
	likedPlaylistID    = "likes"
	wavePlaylistID     = "wave"
	playlistIDPrefix   = "pl:"
	urlTTL             = 45 * time.Second // signed CDN URLs expire after ~1 minute
	maxURLCacheEntries = 1000
)

// Config holds settings for the Yandex Music provider.
type Config struct {
	Enabled bool   // true only when user explicitly sets enabled = true
	Token   string // personal OAuth token
}

// IsSet reports whether the provider should be shown.
func (c Config) IsSet() bool {
	return c.Enabled && strings.TrimSpace(c.Token) != ""
}

// waveState holds the ongoing "Моя волна" radio session so playback reports
// can be fed back and later batches can be fetched for the same session.
type waveState struct {
	sessionID string
	batchID   string
	tracks    []playlist.Track
	keys      []string          // "trackId:albumId" keys for continuation requests
	keyByID   map[string]string // canonical track ID (RealID or ID) -> "trackId:albumId"

	extending    bool            // a continuation fetch is in flight
	extendedFrom string          // yandex id we already continued past
	fresh        map[string]bool // ids appended by the last successful extend
	queued       int             // wave length the live queue should reach after that extend
}

// Provider implements playlist.Provider and provider.Searcher for Yandex Music.
type Provider struct {
	api    *client
	mu     sync.Mutex
	userID uint64

	playlistCache []playlist.PlaylistInfo
	wave          *waveState
	urlCache      map[string]urlEntry
}

type urlEntry struct {
	url string
	at  time.Time
}

// New creates a Yandex Music provider. Authentication is verified lazily on
// the first API call so a temporary outage does not block startup.
func New(token string) *Provider {
	return &Provider{
		api:      newClient(strings.TrimSpace(token)),
		urlCache: map[string]urlEntry{},
	}
}

// NewFromConfig returns a provider, or nil when Yandex Music is not enabled.
func NewFromConfig(cfg Config) *Provider {
	if !cfg.IsSet() {
		return nil
	}
	return New(cfg.Token)
}

// Validate checks that token authenticates against the Yandex Music API.
func Validate(ctx context.Context, token string) error {
	return validateWithBase(ctx, token, defaultAPIBase)
}

func validateWithBase(ctx context.Context, token, apiBase string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("yandex: token is required")
	}
	c := newClient(token)
	c.apiBase = strings.TrimRight(apiBase, "/")
	_, err := c.accountStatus(ctx)
	return err
}

func (p *Provider) Name() string { return "Yandex Music" }

// Refresh clears cached account, playlist, wave session, and stream URL state.
func (p *Provider) Refresh() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.userID = 0
	p.playlistCache = nil
	p.wave = nil
	p.urlCache = map[string]urlEntry{}
}

// CanRefreshPlaylist implements playlist.RefreshablePlaylist: only the wave
// session is ephemeral and benefits from an in-place reload. Regular
// playlists are static server-side objects — refreshing them in place just
// burns API calls.
func (p *Provider) CanRefreshPlaylist(id string) bool {
	return id == wavePlaylistID
}

// accountUserID returns the account user id, verifying the token on first use.
// It takes p.mu itself: all callers must not hold the lock. The network call
// runs without the lock, so a slow first check does not stall ResolveSource.
func (p *Provider) accountUserID(ctx context.Context) (uint64, error) {
	p.mu.Lock()
	uid := p.userID
	p.mu.Unlock()
	if uid != 0 {
		return uid, nil
	}
	uid, err := p.api.accountStatus(ctx)
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	p.userID = uid
	p.mu.Unlock()
	return uid, nil
}

// Playlists returns the user's liked tracks, the personal wave, and their
// playlists.
func (p *Provider) Playlists() ([]playlist.PlaylistInfo, error) {
	p.mu.Lock()
	if p.playlistCache != nil {
		out := append([]playlist.PlaylistInfo(nil), p.playlistCache...)
		p.mu.Unlock()
		return out, nil
	}
	p.mu.Unlock()

	ctx := context.Background()
	uid, err := p.accountUserID(ctx)
	if err != nil {
		return nil, err
	}
	lists, err := p.api.playlists(ctx, uid)
	if err != nil {
		return nil, err
	}

	infos := []playlist.PlaylistInfo{
		{
			ID:      likedPlaylistID,
			Name:    "Liked Tracks",
			Section: "My Music",
		},
		{
			ID:      wavePlaylistID,
			Name:    "Моя волна",
			Section: "My Music",
		},
	}
	for _, list := range lists {
		// Some endpoints omit the owner object; fall back to the top-level
		// uid field, then to the signed-in user.
		owner := list.Owner.UID
		if owner == 0 {
			owner = list.UID
		}
		if owner == 0 {
			owner = uid
		}
		section := "Saved Playlists"
		if owner == uid {
			section = "My Playlists"
		}
		name := strings.TrimSpace(list.Title)
		if name == "" {
			name = "Untitled Playlist"
		}
		infos = append(infos, playlist.PlaylistInfo{
			// Yandex playlist identity is (owner UID, kind); keeping only
			// kind would resolve saved playlists of other owners against
			// the signed-in user.
			ID:         fmt.Sprintf("%s%d:%d", playlistIDPrefix, owner, list.Kind),
			Name:       name,
			TrackCount: list.TrackCount,
			Section:    section,
		})
	}

	p.mu.Lock()
	p.playlistCache = append([]playlist.PlaylistInfo(nil), infos...)
	p.mu.Unlock()
	return infos, nil
}

// Tracks returns the tracks of the liked list, the wave session, or one of
// the user's playlists.
func (p *Provider) Tracks(playlistID string) ([]playlist.Track, error) {
	playlistID = strings.TrimSpace(playlistID)
	ctx := context.Background()
	uid, err := p.accountUserID(ctx)
	if err != nil {
		return nil, err
	}

	var remote []track
	switch {
	case playlistID == likedPlaylistID:
		ids, err := p.api.likedTracks(ctx, uid)
		if err != nil {
			return nil, err
		}
		plain := make([]string, 0, len(ids))
		for _, id := range ids {
			plain = append(plain, plainID(id))
		}
		remote, err = p.api.tracks(ctx, plain)
		if err != nil {
			return nil, err
		}
	case playlistID == wavePlaylistID:
		return p.loadWave(ctx)
	case strings.HasPrefix(playlistID, playlistIDPrefix):
		// ID format: pl:<owner-uid>:<kind>. Use the playlist owner, not the
		// signed-in user — saved playlists belong to someone else.
		parts := strings.SplitN(strings.TrimPrefix(playlistID, playlistIDPrefix), ":", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("yandex: invalid playlist id %q", playlistID)
		}
		owner, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("yandex: invalid playlist id %q", playlistID)
		}
		kind, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("yandex: invalid playlist id %q", playlistID)
		}
		remote, err = p.api.playlistTracks(ctx, owner, kind)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("yandex: unknown playlist id %q", playlistID)
	}
	return p.toPlaylistTracks(remote), nil
}

// loadWave starts a wave session and loads its initial batch plus up to two
// continuation batches, so one load gives roughly fifteen tracks. Refresh()
// discards the session; the next load starts a fresh wave.
func (p *Provider) loadWave(ctx context.Context) ([]playlist.Track, error) {
	p.mu.Lock()
	if p.wave != nil {
		out := append([]playlist.Track(nil), p.wave.tracks...)
		p.mu.Unlock()
		return out, nil
	}
	p.mu.Unlock()

	initial, sessionID, batchID, err := p.api.rotorStartWave(ctx)
	if err != nil {
		return nil, err
	}
	w := &waveState{sessionID: sessionID, batchID: batchID, keyByID: make(map[string]string)}
	w.tracks = p.toPlaylistTracks(initial)
	w.keys = trackKeys(initial)
	w.indexTrackKeys(initial)

	const extraBatches = 2
	for range extraBatches {
		batch, bid, err := p.api.rotorWaveTracks(ctx, sessionID, nil, w.keys)
		if err != nil || len(batch) == 0 {
			// Continuation is best-effort; keep whatever was loaded.
			break
		}
		w.batchID = bid
		w.tracks = append(w.tracks, p.toPlaylistTracks(batch)...)
		w.keys = append(w.keys, trackKeys(batch)...)
		w.indexTrackKeys(batch)
	}

	p.mu.Lock()
	if p.wave == nil {
		p.wave = w
	}
	out := append([]playlist.Track(nil), p.wave.tracks...)
	p.mu.Unlock()
	return out, nil
}

// SearchTracks searches the Yandex Music catalog. Implements provider.Searcher.
func (p *Provider) SearchTracks(ctx context.Context, query string, limit int) ([]playlist.Track, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	found, err := p.api.search(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	return p.toPlaylistTracks(found), nil
}

// toPlaylistTracks converts API tracks to URI-based playlist tracks. Stream
// URLs are resolved lazily at play time, so listing a playlist costs no
// download-info requests and links never expire before playback.
func (p *Provider) toPlaylistTracks(remote []track) []playlist.Track {
	tracks := make([]playlist.Track, 0, len(remote))
	for _, t := range remote {
		id := string(t.ID)
		if id == "" || t.Error != nil {
			continue
		}
		if real := string(t.RealID); real != "" {
			id = real
		}
		tracks = append(tracks, playlist.Track{
			Path:         TrackURIPrefix + id,
			Title:        trackTitle(t),
			Artist:       joinArtists(t.Artists),
			Album:        joinAlbums(t.Albums),
			Year:         albumYear(t.Albums),
			AlbumArtURL:  albumCoverURL(t.Albums),
			DurationSecs: millisToSeconds(t.DurationMs),
			Unplayable:   !t.Available,
			Stream:       true, // resolved to a buffered HTTP stream at play time
			ProviderMeta: map[string]string{provider.MetaYandexID: id},
		})
	}
	return tracks
}

// trackKeys returns "trackId:albumId" keys used by wave continuations and
// feedback events.
func trackKeys(ts []track) []string {
	keys := make([]string, 0, len(ts))
	for _, t := range ts {
		if key, ok := rotorKey(t); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

func rotorKey(t track) (string, bool) {
	id := string(t.ID)
	if id == "" {
		return "", false
	}
	if len(t.Albums) > 0 && t.Albums[0].ID != 0 {
		id = id + ":" + strconv.FormatUint(t.Albums[0].ID, 10)
	}
	return id, true
}

func (w *waveState) indexTrackKeys(ts []track) {
	if w.keyByID == nil {
		w.keyByID = make(map[string]string, len(ts))
	}
	for _, t := range ts {
		id := string(t.ID)
		if id == "" {
			continue
		}
		key := id
		if len(t.Albums) > 0 && t.Albums[0].ID != 0 {
			key = id + ":" + strconv.FormatUint(t.Albums[0].ID, 10)
		}
		w.keyByID[id] = key
		if real := string(t.RealID); real != "" {
			w.keyByID[real] = key
		}
	}
}

func (w *waveState) lookupKey(id string) (string, bool) {
	if k, ok := w.keyByID[id]; ok {
		return k, true
	}
	for _, k := range w.keys {
		if plainID(k) == id {
			return k, true
		}
	}
	return "", false
}

// ResolveSource resolves a yandex:track: URI to a fresh signed stream URL at
// play time. registerPlayerHooks in providers.go registers it as the
// player's SourceResolver.
func (p *Provider) ResolveSource(uri string) (string, error) {
	id, ok := strings.CutPrefix(uri, TrackURIPrefix)
	if !ok || id == "" || strings.ContainsAny(id, "/?#") {
		return "", fmt.Errorf("yandex: invalid track uri %q", uri)
	}
	return p.resolveStreamURL(id, false)
}

// resolveStreamURL returns a signed CDN URL for a track, caching entries for
// urlTTL. force bypasses the cache, for example after the URL expired.
func (p *Provider) resolveStreamURL(trackID string, force bool) (string, error) {
	now := time.Now()
	p.mu.Lock()
	if !force {
		if e, ok := p.urlCache[trackID]; ok {
			if now.Sub(e.at) < urlTTL {
				p.mu.Unlock()
				return e.url, nil
			}
			delete(p.urlCache, trackID)
		}
	}
	p.mu.Unlock()

	u, err := p.api.streamURL(context.Background(), trackID)
	if err != nil {
		return "", err
	}
	now = time.Now()
	p.mu.Lock()
	for k, e := range p.urlCache {
		if now.Sub(e.at) >= urlTTL {
			delete(p.urlCache, k)
		}
	}
	if len(p.urlCache) >= maxURLCacheEntries {
		clear(p.urlCache)
	}
	p.urlCache[trackID] = urlEntry{url: u, at: now}
	p.mu.Unlock()
	return u, nil
}

// CanReportPlayback implements provider.PlaybackReporter.
func (p *Provider) CanReportPlayback(track playlist.Track) bool {
	return yandexTrackID(track) != ""
}

// ReportNowPlaying implements provider.PlaybackReporter.
// When this track is part of the wave and the live queue has nothing after
// it, the next rotor batch is appended before the track finishes.
func (p *Provider) ReportNowPlaying(track playlist.Track, _ time.Duration, _ bool) error {
	err := p.report(track, 0, rotorTrackStarted)
	p.extendWave(track)
	return err
}

// ReportScrobble implements provider.PlaybackReporter.
func (p *Provider) ReportScrobble(track playlist.Track, elapsed, _ time.Duration, _ bool) error {
	return p.report(track, int(elapsed.Seconds()), rotorTrackFinished)
}

// report posts play-audio stats and, when the track belongs to the active
// wave session, a rotor feedback event so the wave adapts to real listening.
func (p *Provider) report(track playlist.Track, playedSeconds int, waveEvent string) error {
	id := yandexTrackID(track)
	if id == "" {
		return nil
	}
	p.mu.Lock()
	uid := p.userID
	var sessionID, batchID, waveKey string
	if p.wave != nil {
		if k, ok := p.wave.lookupKey(id); ok {
			sessionID = p.wave.sessionID
			batchID = p.wave.batchID
			waveKey = k
		}
	}
	p.mu.Unlock()
	if uid == 0 {
		return nil
	}
	ctx := context.Background()
	if err := p.api.reportPlayback(ctx, uid, id, track.DurationSecs, playedSeconds); err != nil {
		return fmt.Errorf("report playback: %w", err)
	}
	if waveKey == "" {
		return nil
	}
	return p.api.rotorWaveFeedback(
		ctx, sessionID, batchID, waveEvent,
		waveKey,
		float64(track.DurationSecs), float64(playedSeconds),
	)
}

// extendWave fetches the next rotor batch and appends its playable tracks to
// the live queue when track belongs to the current wave and that queue has
// nothing playable after it. Shuffle, repeat, and play-next count as tracks
// that follow, so the list grows when that play order is exhausted, whichever
// wave track came last. Tracks are recorded only after queue.add accepts
// them. A failed host call leaves the session unchanged so the same track can
// retry.
func (p *Provider) extendWave(track playlist.Track) {
	id := yandexTrackID(track)
	if id == "" {
		return
	}
	p.mu.Lock()
	w := p.wave
	if w == nil || w.extending || w.extendedFrom == id {
		p.mu.Unlock()
		return
	}
	if _, ok := w.lookupKey(id); !ok {
		p.mu.Unlock()
		return
	}
	w.extending = true
	sessionID := w.sessionID
	keys := append([]string(nil), w.keys...)
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		if p.wave == w {
			w.extending = false
		}
		p.mu.Unlock()
	}()

	beforeLen, ok := p.queueIsWaveTail(w, id)
	if !ok {
		return
	}

	// A batch of unavailable tracks must not stick the tail and stop the wave.
	// Bound the skips so one now-playing report cannot walk the radio forever.
	const maxUnplayableBatches = 3
	for range maxUnplayableBatches {
		batch, bid, err := p.api.rotorWaveTracks(context.Background(), sessionID, nil, keys)
		if err != nil || p.waveGone(w) {
			return
		}
		if len(batch) == 0 {
			p.mu.Lock()
			if p.wave == w {
				w.extendedFrom = id
			}
			p.mu.Unlock()
			return
		}

		accepted, commit, ok := p.enqueuePlayable(w, batch)
		if !ok || p.waveGone(w) {
			return
		}
		p.mu.Lock()
		if p.wave != w {
			p.mu.Unlock()
			return
		}
		w.batchID = bid
		w.keys = append(w.keys, commit...)
		w.indexCommitted(batch, commit)
		keys = append([]string(nil), w.keys...)
		if len(accepted) == 0 {
			p.mu.Unlock()
			continue
		}
		w.tracks = append(w.tracks, accepted...)
		w.extendedFrom = id
		w.fresh = make(map[string]bool, len(accepted))
		for _, tr := range accepted {
			w.fresh[yandexTrackID(tr)] = true
		}
		w.queued = beforeLen + len(accepted)
		p.mu.Unlock()
		return
	}
}

// queueIsWaveTail reports whether the live queue is this wave and has nothing
// playable after the current track, along with the current live queue length.
// Another playlist that merely ends on a wave track does not qualify. A track
// from the batch just appended does not qualify until the player has those
// tracks in the queue, so a shuffle of that batch cannot request another one
// before the first lands.
func (p *Provider) queueIsWaveTail(w *waveState, playing string) (int, bool) {
	more, err := queueHasNext()
	if err != nil || more {
		return 0, false
	}
	var rows []struct {
		Path string            `json:"path"`
		Meta map[string]string `json:"meta"`
	}
	if err := cliamp.Call("queue.list", map[string]any{}, &rows); err != nil || len(rows) == 0 {
		return 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wave != w {
		return 0, false
	}
	if w.fresh[playing] && len(rows) < w.queued {
		return 0, false
	}
	for _, row := range rows {
		id := yandexTrackID(playlist.Track{Path: row.Path, ProviderMeta: row.Meta})
		if _, ok := w.lookupKey(id); !ok {
			return 0, false
		}
	}
	return len(rows), true
}

// waveGone reports whether Refresh replaced the session w was fetched for.
func (p *Provider) waveGone(w *waveState) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wave != w
}

// enqueuePlayable appends the playable tracks of batch that the host accepts.
// commit lists rotor keys for accepted tracks and for tracks that were not
// offered to the queue (unavailable or erroneous), so the next fetch does not
// repeat them. ok is false when the session was replaced or queue.add failed
// before any track was accepted; the caller then leaves the session unchanged.
func (p *Provider) enqueuePlayable(w *waveState, batch []track) (accepted []playlist.Track, commit []string, ok bool) {
	type offer struct {
		track playlist.Track
		key   string
	}
	var playable []offer
	skipped := map[string]bool{}
	for _, remote := range batch {
		key, hasKey := rotorKey(remote)
		converted := p.toPlaylistTracks([]track{remote})
		if len(converted) == 0 || converted[0].Unplayable {
			if hasKey {
				skipped[key] = true
			}
			continue
		}
		if !hasKey {
			continue
		}
		playable = append(playable, offer{track: converted[0], key: key})
	}
	acceptedKeys := map[string]bool{}
	for _, item := range playable {
		if p.waveGone(w) {
			return nil, nil, false
		}
		if err := enqueueWaveTrack(item.track); err != nil {
			if len(accepted) == 0 {
				return nil, nil, false
			}
			break
		}
		accepted = append(accepted, item.track)
		acceptedKeys[item.key] = true
	}
	for _, remote := range batch {
		key, hasKey := rotorKey(remote)
		if !hasKey {
			continue
		}
		if skipped[key] || acceptedKeys[key] {
			commit = append(commit, key)
		}
	}
	return accepted, commit, true
}

// indexCommitted records rotor keys that were kept from batch.
func (w *waveState) indexCommitted(batch []track, commit []string) {
	keep := map[string]bool{}
	for _, key := range commit {
		keep[key] = true
	}
	var kept []track
	for _, tr := range batch {
		key, ok := rotorKey(tr)
		if ok && keep[key] {
			kept = append(kept, tr)
		}
	}
	w.indexTrackKeys(kept)
}

func queueHasNext() (bool, error) {
	var state struct {
		HasNext bool `json:"has_next"`
	}
	if err := cliamp.Call("queue.get", map[string]any{}, &state); err != nil {
		return false, err
	}
	return state.HasNext, nil
}

func enqueueWaveTrack(track playlist.Track) error {
	id := yandexTrackID(track)
	if id == "" {
		return fmt.Errorf("yandex: track has no id")
	}
	return cliamp.Call("queue.add", map[string]any{
		"track": map[string]any{
			"path":          pluginTrackPrefix + url.PathEscape(id),
			"title":         track.Title,
			"artist":        track.Artist,
			"album":         track.Album,
			"genre":         track.Genre,
			"year":          track.Year,
			"track_number":  track.TrackNumber,
			"duration":      track.DurationSecs,
			"stream":        true,
			"album_art_url": track.AlbumArtURL,
		},
	}, nil)
}

// yandexTrackID returns the catalog id carried in metadata or in a player path.
// Tracks appended with queue.add come back as plugin://yandex/<id> without metadata.
func yandexTrackID(track playlist.Track) string {
	if id := track.Meta(provider.MetaYandexID); id != "" {
		return id
	}
	if rest, ok := strings.CutPrefix(track.Path, pluginTrackPrefix); ok {
		id, err := url.PathUnescape(rest)
		if err != nil || id == "" || strings.ContainsAny(id, "/?#") {
			return ""
		}
		return id
	}
	if rest, ok := strings.CutPrefix(track.Path, TrackURIPrefix); ok && rest != "" && !strings.ContainsAny(rest, "/?#") {
		return rest
	}
	return ""
}

// CanFavoriteTrack reports whether track belongs to Yandex Music.
func (p *Provider) CanFavoriteTrack(track playlist.Track) bool {
	return yandexTrackID(track) != ""
}

// SetTrackFavorite likes or unlikes a track on the Yandex Music service.
func (p *Provider) SetTrackFavorite(ctx context.Context, track playlist.Track, favorite bool) error {
	id := yandexTrackID(track)
	if id == "" {
		return fmt.Errorf("yandex: track has no id")
	}
	uid, err := p.accountUserID(ctx)
	if err != nil {
		return err
	}
	if favorite {
		return p.api.likeTracks(ctx, uid, []string{id})
	}
	return p.api.unlikeTracks(ctx, uid, []string{id})
}

func trackTitle(t track) string {
	title := strings.TrimSpace(t.Title)
	if version := strings.TrimSpace(t.Version); version != "" {
		title = title + " (" + version + ")"
	}
	return title
}

func joinArtists(artists []artist) string {
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		if name := strings.TrimSpace(a.Name); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

func joinAlbums(albums []album) string {
	names := make([]string, 0, len(albums))
	for _, a := range albums {
		if name := strings.TrimSpace(a.Title); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

func albumYear(albums []album) int {
	for _, a := range albums {
		if a.Year > 0 {
			return a.Year
		}
	}
	return 0
}

// albumCoverURL returns the first album cover the response carries. Yandex
// hands out a template whose "%%" placeholder selects the size, usually on the
// avatars.yandex.net host; the scheme is added or upgraded so the daemon can
// publish it, since only HTTPS URLs are accepted.
func albumCoverURL(albums []album) string {
	for _, a := range albums {
		uri := strings.TrimSpace(a.CoverURI)
		if uri == "" {
			continue
		}
		uri = strings.ReplaceAll(uri, "%%", "400x400")
		switch {
		case strings.HasPrefix(uri, "//"):
			return "https:" + uri
		case strings.HasPrefix(uri, "http://"):
			return "https://" + strings.TrimPrefix(uri, "http://")
		case strings.HasPrefix(uri, "https://"):
			return uri
		default:
			return "https://" + uri
		}
	}
	return ""
}

func millisToSeconds(ms int) int {
	if ms <= 0 {
		return 0
	}
	return (ms + 999) / 1000
}
