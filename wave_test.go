package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cliamp/provider-yandex/playlist"
	"github.com/cliamp/provider-yandex/provider"
	cliamp "github.com/cliamp/provider-yandex/sdk"
)

func writeResult(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"result": v})
}

// newTestProvider returns a provider backed by an httptest server implementing
// the endpoints the provider calls, plus the collected request log.
func newTestProvider(t *testing.T, waveBatches [][]track) (*Provider, *requestLog) {
	t.Helper()
	log := &requestLog{}

	mux := http.NewServeMux()
	mux.HandleFunc("/account/status", func(w http.ResponseWriter, r *http.Request) {
		log.add("/account/status", nil)
		writeResult(w, map[string]any{"account": map[string]any{"uid": 42}})
	})
	mux.HandleFunc("/rotor/session/new", func(w http.ResponseWriter, r *http.Request) {
		log.add("/rotor/session/new", r)
		seq := make([]map[string]any, 0, 2)
		for i, tr := range waveBatches[0] {
			if i >= 2 {
				break
			}
			seq = append(seq, map[string]any{"type": "track", "track": tr})
		}
		writeResult(w, map[string]any{
			"sequence":       seq,
			"batchId":        "batch-0",
			"radioSessionId": "session-1",
		})
	})
	mux.HandleFunc("/rotor/session/session-1/tracks", func(w http.ResponseWriter, r *http.Request) {
		log.add("/rotor/session/session-1/tracks", r)
		var body struct {
			Feedbacks []json.RawMessage `json:"feedbacks"`
			Queue     []string          `json:"queue"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		idx := log.addQueue(body.Queue)
		if idx >= len(waveBatches) {
			writeResult(w, map[string]any{"sequence": []any{}, "batchId": "batch-end"})
			return
		}
		seq := make([]map[string]any, 0, len(waveBatches[idx]))
		for _, tr := range waveBatches[idx] {
			seq = append(seq, map[string]any{"type": "track", "track": tr})
		}
		writeResult(w, map[string]any{
			"sequence": seq,
			"batchId":  fmt.Sprintf("batch-%d", idx),
		})
	})
	mux.HandleFunc("/rotor/session/session-1/feedback", func(w http.ResponseWriter, r *http.Request) {
		var body rotorFeedback
		json.NewDecoder(r.Body).Decode(&body)
		log.add("/rotor/session/session-1/feedback", &body)
		writeResult(w, "ok")
	})
	mux.HandleFunc("/play-audio", func(w http.ResponseWriter, r *http.Request) {
		log.add("/play-audio", r)
		writeResult(w, "ok")
	})

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	p := New("test-token")
	p.api.apiBase = ts.URL
	return p, log
}

type requestLog struct {
	mu     sync.Mutex
	paths  []string
	bodies []any
	queues [][]string
}

func (l *requestLog) add(path string, body any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paths = append(l.paths, path)
	if body != nil {
		l.bodies = append(l.bodies, body)
	}
}

func (l *requestLog) addQueue(q []string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.queues = append(l.queues, append([]string(nil), q...))
	return len(l.queues)
}

func (l *requestLog) count(path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, p := range l.paths {
		if p == path {
			n++
		}
	}
	return n
}

func TestLoadWaveWithContinuations(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}, {ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Albums: []album{{ID: 14}}}, {ID: "5", Albums: []album{{ID: 15}}}},
	})

	tracks, err := p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	if len(tracks) != 5 {
		t.Fatalf("got %d wave tracks, want 5", len(tracks))
	}
	for i, tr := range tracks {
		want := TrackURIPrefix + strconv.Itoa(i+1)
		if tr.Path != want {
			t.Errorf("tracks[%d].Path = %q, want %q", i, tr.Path, want)
		}
	}
	// Continuation requests must carry the queue of previously served keys.
	if len(log.queues) != 2 {
		t.Fatalf("got %d continuation requests, want 2", len(log.queues))
	}
	wantFirst := []string{"1:11", "2:12"}
	for i, k := range wantFirst {
		if log.queues[0][i] != k {
			t.Errorf("queue[0][%d] = %q, want %q", i, log.queues[0][i], k)
		}
	}
	if len(log.queues[1]) != 3 || log.queues[1][2] != "3:13" {
		t.Errorf("queue[1] = %v, want cumulative keys", log.queues[1])
	}
	// Second load must reuse the cached session without new API calls.
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("second Tracks(wave) error = %v", err)
	}
	if n := log.count("/rotor/session/new"); n != 1 {
		t.Errorf("session/new called %d times, want 1", n)
	}
}

func TestWavePlaybackFeedback(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", DurationMs: 180000, Albums: []album{{ID: 11}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}

	tr := playlist.Track{
		Path:         TrackURIPrefix + "1",
		DurationSecs: 180,
		ProviderMeta: map[string]string{provider.MetaYandexID: "1"},
	}
	if err := p.ReportNowPlaying(tr, 0, true); err != nil {
		t.Fatalf("ReportNowPlaying error = %v", err)
	}
	if err := p.ReportScrobble(tr, 180_000_000_000, 180_000_000_000, true); err != nil {
		t.Fatalf("ReportScrobble error = %v", err)
	}

	n := log.count("/rotor/session/session-1/feedback")
	if n != 2 {
		t.Fatalf("got %d feedback events, want 2", n)
	}
	var types []string
	for _, b := range log.bodies {
		if fb, ok := b.(*rotorFeedback); ok {
			types = append(types, fb.Event.Type)
			if fb.Event.TrackID != "1:11" {
				t.Errorf("feedback TrackID = %q, want %q", fb.Event.TrackID, "1:11")
			}
			if fb.BatchID == "" {
				t.Error("feedback BatchID is empty")
			}
		}
	}
	if len(types) != 2 || types[0] != rotorTrackStarted || types[1] != rotorTrackFinished {
		t.Errorf("feedback types = %v, want [trackStarted trackFinished]", types)
	}
}

func TestWaveExtendsWhenNothingFollows(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Title: "one", Albums: []album{{ID: 11}}}},
		{{ID: "2", Title: "two", Albums: []album{{ID: 12}}}},
		{{ID: "3", Title: "three", Albums: []album{{ID: 13}}}},
		{{ID: "4", Title: "four", Available: true, Albums: []album{{ID: 14}}}},
		{{ID: "5", Title: "five", Available: true, Albums: []album{{ID: 15}}}},
	})
	loaded, err := p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("loaded %d tracks, want 3", len(loaded))
	}

	hasNext := true
	var added []string
	stubQueue(t, func() bool { return hasNext }, &added)

	if err := p.ReportNowPlaying(waveTrack("1"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(early) error = %v", err)
	}
	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(tail, more queued) error = %v", err)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 2 {
		t.Fatalf("continuations while tracks remain = %d, want 2", got)
	}
	if len(added) != 0 {
		t.Fatalf("queue.add calls while tracks remain = %d, want 0", len(added))
	}

	hasNext = false
	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(tail) error = %v", err)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 3 {
		t.Fatalf("continuations after the tail = %d, want 3", got)
	}
	if len(log.queues) < 3 || strings.Join(log.queues[2], ",") != "1:11,2:12,3:13" {
		t.Errorf("extend queue = %v, want 1:11,2:12,3:13", log.queues)
	}
	if len(added) != 1 || added[0] != pluginTrackPrefix+"4" {
		t.Fatalf("queue.add = %v, want [%s4]", added, pluginTrackPrefix)
	}
	// The same tail must not fetch another batch.
	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("second ReportNowPlaying(tail) error = %v", err)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 3 {
		t.Fatalf("continuations after a repeated tail = %d, want 3", got)
	}

	// A track the host stored without metadata still belongs to the wave.
	tail := playlist.Track{Path: pluginTrackPrefix + "4", Title: "four"}
	if err := p.ReportNowPlaying(tail, 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(plugin path) error = %v", err)
	}
	if len(added) != 2 || added[1] != pluginTrackPrefix+"5" {
		t.Fatalf("second queue.add = %v, want %s5", added, pluginTrackPrefix)
	}
	var feedback bool
	for _, b := range log.bodies {
		if fb, ok := b.(*rotorFeedback); ok && fb.Event.TrackID == "4:14" && fb.Event.Type == rotorTrackStarted {
			feedback = true
		}
	}
	if !feedback {
		t.Error("plugin path did not send wave feedback")
	}
	if !p.CanReportPlayback(tail) || !p.CanFavoriteTrack(tail) {
		t.Error("plugin path was not recognized as a Yandex track")
	}
	if err := p.ReportScrobble(tail, 10, 180, true); err != nil {
		t.Fatalf("ReportScrobble(plugin path) error = %v", err)
	}

	if err := p.ReportNowPlaying(playlist.Track{Title: "local"}, 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(local) error = %v", err)
	}
	if len(added) != 2 {
		t.Fatalf("local track appended wave tracks: %v", added)
	}

	got, err := p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks(wave) after extend error = %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("cached wave has %d tracks, want 5", len(got))
	}
}

func TestWaveExtendsWhenShuffleEndsEarly(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Title: "four", Available: true, Albums: []album{{ID: 14}}}},
		{{ID: "5", Title: "five", Available: true, Albums: []album{{ID: 15}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	var added []string
	stubQueue(t, func() bool { return false }, &added)

	// Shuffle saved an earlier row for last. The list still has songs below it.
	if err := p.ReportNowPlaying(waveTrack("1"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying error = %v", err)
	}
	if len(added) != 1 || added[0] != pluginTrackPrefix+"4" {
		t.Fatalf("queue.add = %v, want %s4", added, pluginTrackPrefix)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 3 {
		t.Fatalf("continuations = %d, want 3", got)
	}

	// The new track starts before the player has the rest of that batch.
	short := cliamp.Call
	cliamp.Call = func(op string, params, result any) error {
		if op == "queue.list" {
			raw, err := json.Marshal([]map[string]string{
				{"path": pluginTrackPrefix + "1"},
				{"path": pluginTrackPrefix + "2"},
				{"path": pluginTrackPrefix + "3"},
			})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, result)
		}
		return short(op, params, result)
	}
	if err := p.ReportNowPlaying(waveTrack("4"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(new) error = %v", err)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 3 {
		t.Fatalf("continuations before the batch lands = %d, want 3", got)
	}

	cliamp.Call = short
	if err := p.ReportNowPlaying(waveTrack("2"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying(later end) error = %v", err)
	}
	if len(added) != 2 || added[1] != pluginTrackPrefix+"5" {
		t.Fatalf("second queue.add = %v, want %s5", added, pluginTrackPrefix)
	}
}

func TestWaveExtendsAfterTrackRemovedFromQueue(t *testing.T) {
	p, _ := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Title: "four", Available: true, Albums: []album{{ID: 14}}}},
		{{ID: "5", Title: "five", Available: true, Albums: []album{{ID: 15}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	// Simulate the user deleting track 1 from the live queue before extending.
	queue := []string{pluginTrackPrefix + "2", pluginTrackPrefix + "3"}
	prev := cliamp.Call
	t.Cleanup(func() { cliamp.Call = prev })
	cliamp.Call = func(op string, params, result any) error {
		switch op {
		case "queue.get":
			raw, _ := json.Marshal(map[string]any{"has_next": false})
			return json.Unmarshal(raw, result)
		case "queue.list":
			rows := make([]map[string]string, len(queue))
			for i, path := range queue {
				rows[i] = map[string]string{"path": path}
			}
			raw, _ := json.Marshal(rows)
			return json.Unmarshal(raw, result)
		case "queue.add":
			raw, _ := json.Marshal(params)
			var body struct {
				Track struct {
					Path string `json:"path"`
				} `json:"track"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				return err
			}
			queue = append(queue, body.Track.Path)
			return nil
		default:
			return fmt.Errorf("unexpected host call %s", op)
		}
	}

	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("first extend error = %v", err)
	}
	if len(queue) != 3 || queue[2] != pluginTrackPrefix+"4" {
		t.Fatalf("queue after first extend = %v, want track 4 appended", queue)
	}
	if err := p.ReportNowPlaying(playlist.Track{Path: pluginTrackPrefix + "4"}, 0, true); err != nil {
		t.Fatalf("second extend error = %v", err)
	}
	if len(queue) != 4 || queue[3] != pluginTrackPrefix+"5" {
		t.Fatalf("queue after second extend = %v, want track 5 appended", queue)
	}
}

func TestWaveExtendRetriesWhenQueueAddFails(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Title: "four", Available: true, Albums: []album{{ID: 14}}}},
		{{ID: "5", Title: "five", Available: true, Albums: []album{{ID: 15}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	var added []string
	failAdd := true
	stubQueue(t, func() bool { return false }, &added)
	prev := cliamp.Call
	cliamp.Call = func(op string, params, result any) error {
		if op == "queue.add" && failAdd {
			failAdd = false
			return fmt.Errorf("queue.add rejected")
		}
		return prev(op, params, result)
	}

	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying error = %v", err)
	}
	got, err := p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks error = %v", err)
	}
	if len(got) != 3 || len(added) != 0 {
		t.Fatalf("rejected batch was kept: tracks=%d added=%v", len(got), added)
	}

	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("retry ReportNowPlaying error = %v", err)
	}
	got, err = p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks after retry error = %v", err)
	}
	if len(added) != 1 || added[0] != pluginTrackPrefix+"5" {
		t.Fatalf("retry queue.add = %v, want %s5", added, pluginTrackPrefix)
	}
	if len(got) != 4 || yandexTrackID(got[len(got)-1]) != "5" {
		t.Fatalf("wave after retry = %d tracks ending %q", len(got), yandexTrackID(got[len(got)-1]))
	}
	if log.count("/rotor/session/session-1/tracks") != 4 {
		t.Fatalf("continuations = %d, want 4", log.count("/rotor/session/session-1/tracks"))
	}
}

func TestWaveExtendSkipsUnplayableBatch(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Available: false, Albums: []album{{ID: 14}}}},
		{{ID: "5", Title: "five", Available: true, Albums: []album{{ID: 15}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	var added []string
	stubQueue(t, func() bool { return false }, &added)
	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying error = %v", err)
	}
	if len(added) != 1 || added[0] != pluginTrackPrefix+"5" {
		t.Fatalf("queue.add = %v, want playable %s5", added, pluginTrackPrefix)
	}
	if len(log.queues) < 4 || !strings.Contains(strings.Join(log.queues[3], ","), "4:14") {
		t.Errorf("follow-up queue = %v, want key 4:14 recorded", log.queues)
	}
	got, err := p.Tracks(wavePlaylistID)
	if err != nil {
		t.Fatalf("Tracks error = %v", err)
	}
	for _, tr := range got {
		if yandexTrackID(tr) == "4" {
			t.Fatal("unplayable track was added to the wave")
		}
	}
}

func TestWaveExtendIgnoresOtherPlaylist(t *testing.T) {
	p, log := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Available: true, Albums: []album{{ID: 13}}}},
		{{ID: "4", Available: true, Albums: []album{{ID: 14}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	prev := cliamp.Call
	t.Cleanup(func() { cliamp.Call = prev })
	cliamp.Call = func(op string, params, result any) error {
		switch op {
		case "queue.get":
			raw, _ := json.Marshal(map[string]any{"has_next": false})
			return json.Unmarshal(raw, result)
		case "queue.list":
			raw, _ := json.Marshal([]map[string]string{{"path": "/music/likes.mp3"}})
			return json.Unmarshal(raw, result)
		default:
			return fmt.Errorf("unexpected host call %s", op)
		}
	}
	if err := p.ReportNowPlaying(waveTrack("3"), 0, true); err != nil {
		t.Fatalf("ReportNowPlaying error = %v", err)
	}
	if got := log.count("/rotor/session/session-1/tracks"); got != 2 {
		t.Fatalf("continuations = %d, want 2", got)
	}
}

func TestWaveExtendConcurrentWithRefresh(t *testing.T) {
	p, _ := newTestProvider(t, [][]track{
		{{ID: "1", Albums: []album{{ID: 11}}}},
		{{ID: "2", Albums: []album{{ID: 12}}}},
		{{ID: "3", Albums: []album{{ID: 13}}}},
		{{ID: "4", Available: true, Albums: []album{{ID: 14}}}},
	})
	if _, err := p.Tracks(wavePlaylistID); err != nil {
		t.Fatalf("Tracks(wave) error = %v", err)
	}
	var added []string
	var mu sync.Mutex
	prev := cliamp.Call
	t.Cleanup(func() { cliamp.Call = prev })
	cliamp.Call = func(op string, params, result any) error {
		switch op {
		case "queue.get":
			raw, err := json.Marshal(map[string]any{"has_next": false})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, result)
		case "queue.list":
			raw, err := json.Marshal([]map[string]string{{"path": pluginTrackPrefix + "3"}})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, result)
		case "queue.add":
			mu.Lock()
			added = append(added, "add")
			mu.Unlock()
			return nil
		default:
			return fmt.Errorf("unexpected host call %s", op)
		}
	}
	tail := waveTrack("3")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			_ = p.ReportNowPlaying(tail, 0, true)
		}()
		go func() {
			defer wg.Done()
			_ = p.ReportScrobble(tail, time.Second, 3*time.Minute, true)
		}()
		go func() {
			defer wg.Done()
			p.Refresh()
		}()
	}
	wg.Wait()
}

func TestYandexTrackID(t *testing.T) {
	cases := []struct {
		track playlist.Track
		want  string
	}{
		{playlist.Track{ProviderMeta: map[string]string{provider.MetaYandexID: "9"}}, "9"},
		{playlist.Track{Path: pluginTrackPrefix + "42"}, "42"},
		{playlist.Track{Path: pluginTrackPrefix + "a%2Fb"}, ""},
		{playlist.Track{Path: TrackURIPrefix + "7"}, "7"},
		{playlist.Track{Path: pluginTrackPrefix + "1/2"}, ""},
		{playlist.Track{Path: "plugin://other/1"}, ""},
		{playlist.Track{Path: pluginTrackPrefix}, ""},
		{playlist.Track{Path: TrackURIPrefix}, ""},
		{playlist.Track{Path: pluginTrackPrefix + "1?x"}, ""},
		{playlist.Track{Path: pluginTrackPrefix + "1#x"}, ""},
		{playlist.Track{Path: pluginTrackPrefix + "1%3Fx"}, ""},
		{playlist.Track{Path: pluginTrackPrefix + "1%23x"}, ""},
		{playlist.Track{Title: "no"}, ""},
	}
	for _, tc := range cases {
		if got := yandexTrackID(tc.track); got != tc.want {
			t.Errorf("yandexTrackID(%q) = %q, want %q", tc.track.Path, got, tc.want)
		}
	}
}

func waveTrack(id string) playlist.Track {
	return playlist.Track{
		Path:         TrackURIPrefix + id,
		ProviderMeta: map[string]string{provider.MetaYandexID: id},
	}
}

func stubQueue(t *testing.T, hasNext func() bool, added *[]string) {
	t.Helper()
	prev := cliamp.Call
	t.Cleanup(func() { cliamp.Call = prev })
	cliamp.Call = func(op string, params, result any) error {
		switch op {
		case "queue.get":
			raw, err := json.Marshal(map[string]any{"has_next": hasNext()})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, result)
		case "queue.list":
			rows := []map[string]string{
				{"path": pluginTrackPrefix + "1"},
				{"path": pluginTrackPrefix + "2"},
				{"path": pluginTrackPrefix + "3"},
			}
			for _, path := range *added {
				rows = append(rows, map[string]string{"path": path})
			}
			raw, err := json.Marshal(rows)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, result)
		case "queue.add":
			raw, err := json.Marshal(params)
			if err != nil {
				return err
			}
			var body struct {
				Track struct {
					Path   string `json:"path"`
					Stream bool   `json:"stream"`
				} `json:"track"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				return err
			}
			if !body.Track.Stream {
				t.Errorf("queue.add %s stream = false", body.Track.Path)
			}
			*added = append(*added, body.Track.Path)
			return nil
		default:
			return fmt.Errorf("unexpected host call %s", op)
		}
	}
}

func TestResolveStreamURLCached(t *testing.T) {
	// The default guard only allows HTTPS *.yandex.net; point it at the
	// local httptest server for the duration of the test.
	origGuard := fullDownloadInfoGuard
	fullDownloadInfoGuard = func(infoURL string) error { return nil }
	defer func() { fullDownloadInfoGuard = origGuard }()

	var dlCalls int
	var mu sync.Mutex
	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/tracks/77/download-info":
			mu.Lock()
			dlCalls++
			mu.Unlock()
			writeResult(w, []map[string]any{{
				"codec":           "mp3",
				"bitrateInKbps":   320,
				"downloadInfoUrl": tsURL + "/dl?sign=x&ts=y",
			}})
		case r.URL.Path == "/dl":
			// The download info endpoint returns a bare JSON object, not the
			// API result envelope.
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"host": r.Host, "path": "/get-mp3/x", "ts": "1", "s": "abc"})
		default:
			http.NotFound(w, r)
		}
	}))
	tsURL = ts.URL
	defer ts.Close()

	p := New("test-token")
	p.api.apiBase = ts.URL

	u1, err := p.resolveStreamURL("77", false)
	if err != nil {
		t.Fatalf("resolveStreamURL error = %v", err)
	}
	if u1 == "" {
		t.Fatal("resolveStreamURL returned empty URL")
	}
	// Second non-forced call must hit the cache.
	if _, err := p.resolveStreamURL("77", false); err != nil {
		t.Fatalf("cached resolveStreamURL error = %v", err)
	}
	mu.Lock()
	calls := dlCalls
	mu.Unlock()
	if calls != 1 {
		t.Errorf("download-info called %d times, want 1", calls)
	}
	// Forced call must bypass the cache.
	if _, err := p.resolveStreamURL("77", true); err != nil {
		t.Fatalf("forced resolveStreamURL error = %v", err)
	}
	mu.Lock()
	calls = dlCalls
	mu.Unlock()
	if calls != 2 {
		t.Errorf("download-info called %d times after force, want 2", calls)
	}
}

func TestBuildStreamURLEndToEnd(t *testing.T) {
	// The download-info URL points at the API server; the signed URL must
	// include the secret hash, ts, and path from the JSON download info.
	info := downloadInfo{Codec: "mp3", DownloadInfoURL: "https://api.example/dl?sign=x"}
	full := fullDownloadInfo{Host: "api.example", Path: "/get-mp3/abc", Ts: "42", S: "zz"}
	got, err := buildStreamURL(info, full)
	if err != nil {
		t.Fatalf("buildStreamURL() error = %v", err)
	}
	want := "https://api.example/get-mp3/" + md5Hex(trackURISecret+"get-mp3/abc"+"zz") + "/42/get-mp3/abc"
	if got != want {
		t.Errorf("buildStreamURL() = %q, want %q", got, want)
	}
}

func TestDownloadInfoClientRedirectGuard(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"host":"evil.example","path":"/x.mp3","ts":"1","s":"2"}`))
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/secret", http.StatusFound)
	}))
	defer redirector.Close()

	origGuard := fullDownloadInfoGuard
	t.Cleanup(func() { fullDownloadInfoGuard = origGuard })
	// Allow initial test server URL, reject redirect to target.
	fullDownloadInfoGuard = func(infoURL string) error {
		if strings.HasPrefix(infoURL, redirector.URL) {
			return nil
		}
		return origGuard(infoURL)
	}

	c := newClient("tok")
	_, err := c.fullDownloadInfo(t.Context(), redirector.URL+"/dl?sign=x")
	if err == nil || !strings.Contains(err.Error(), "untrusted download info URL") {
		t.Fatalf("fullDownloadInfo redirect error = %v, want untrusted download info URL", err)
	}
}

func TestDecodeCapsResponseBody(t *testing.T) {
	t.Run("api response body cap", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"result":{"title":"` + strings.Repeat("x", maxResponseBody) + `"}}`))
		}))
		defer srv.Close()

		c := newClient("tok")
		c.apiBase = srv.URL
		if _, err := c.accountStatus(t.Context()); err == nil || !strings.Contains(err.Error(), "response too large") {
			t.Fatalf("accountStatus() error = %v, want response too large", err)
		}
	})

	t.Run("download info body cap", func(t *testing.T) {
		origGuard := fullDownloadInfoGuard
		fullDownloadInfoGuard = func(string) error { return nil }
		t.Cleanup(func() { fullDownloadInfoGuard = origGuard })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"host":"` + strings.Repeat("a", maxDownloadInfoBody) + `"}`))
		}))
		defer srv.Close()

		c := newClient("tok")
		if _, err := c.fullDownloadInfo(t.Context(), srv.URL+"/dl?sign=x"); err == nil || !strings.Contains(err.Error(), "response too large") {
			t.Fatalf("fullDownloadInfo() error = %v, want response too large", err)
		}
	})
}

func TestURLCacheEvictsExpiredEntries(t *testing.T) {
	origGuard := fullDownloadInfoGuard
	fullDownloadInfoGuard = func(string) error { return nil }
	t.Cleanup(func() { fullDownloadInfoGuard = origGuard })

	var tsURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tracks/2/download-info":
			writeResult(w, []map[string]any{{
				"codec":           "mp3",
				"bitrateInKbps":   320,
				"downloadInfoUrl": tsURL + "/dl?sign=x",
			}})
		case "/dl":
			_ = json.NewEncoder(w).Encode(map[string]any{"host": r.Host, "path": "/get-mp3/x", "ts": "1", "s": "abc"})
		}
	}))
	tsURL = ts.URL
	defer ts.Close()

	p := New("tok")
	p.api.apiBase = ts.URL
	p.urlCache["expired"] = urlEntry{url: "https://old", at: time.Now().Add(-2 * urlTTL)}
	p.urlCache["fresh"] = urlEntry{url: "https://fresh", at: time.Now()}

	if _, err := p.resolveStreamURL("2", false); err != nil {
		t.Fatalf("resolveStreamURL error = %v", err)
	}
	p.mu.Lock()
	_, hasExpired := p.urlCache["expired"]
	_, hasFresh := p.urlCache["fresh"]
	_, hasNew := p.urlCache["2"]
	p.mu.Unlock()
	if hasExpired {
		t.Error("expired urlCache entry was not evicted")
	}
	if !hasFresh || !hasNew {
		t.Errorf("fresh=%v new=%v, want both kept", hasFresh, hasNew)
	}
}
