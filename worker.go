package main

import (
	"sync"
	"time"
)

// workerState is what the health endpoint reports about the background sync.
type workerState struct {
	mu        sync.Mutex
	running   bool
	lastStart int64
	lastEnd   int64
	lastCount int
	lastError string
	series    int
	volumes   int
}

func (w *workerState) snapshot() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	return map[string]any{
		"running":     w.running,
		"lastStart":   w.lastStart,
		"lastEnd":     w.lastEnd,
		"lastChecked": w.lastCount,
		"lastError":   w.lastError,
		"series":      w.series,
		"volumes":     w.volumes,
	}
}

func (w *workerState) set(fn func()) {
	w.mu.Lock()
	fn()
	w.mu.Unlock()
}

// startWorker runs the background sync: discover every series once, then keep
// re-checking the ones whose data is older than the cache TTL.
func (s *Server) startWorker() {
	if !s.cfg.Worker {
		logf("background worker disabled (WORKER=false)")
		return
	}
	if s.cfg.APIToken == "" {
		logf("background worker idle: set ABS_API_TOKEN to enable unattended syncing")
		return
	}

	go func() {
		// let the HTTP server bind before the first ABS call
		time.Sleep(5 * time.Second)
		s.workerCycle()

		ticker := time.NewTicker(s.cfg.RefreshInterval)
		defer ticker.Stop()
		flush := time.NewTicker(15 * time.Minute)
		defer flush.Stop()
		for {
			select {
			case <-ticker.C:
				s.workerCycle()
			case <-flush.C:
				// Delivers anything held back by quiet hours.
				s.flushNotifications()
			}
		}
	}()
}

func (s *Server) workerCycle() {
	if !s.worker.begin() {
		return
	}
	defer s.worker.end()

	s.discoverSeries()

	n := s.refreshDue()
	s.flushNotifications()
	series, volumes := s.store.DB().Stats()
	s.worker.set(func() {
		s.worker.lastCount = n
		s.worker.series = series
		s.worker.volumes = volumes
	})
	logf("worker cycle finished: %d series refreshed, %d series / %d volumes stored", n, series, volumes)
}

func (w *workerState) begin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return false
	}
	w.running = true
	w.lastStart = nowUnix()
	return true
}

func (w *workerState) end() {
	w.mu.Lock()
	w.running = false
	w.lastEnd = nowUnix()
	w.mu.Unlock()
}

// discoverSeries makes sure every series that exists in Audiobookshelf has a row
// here, so a brand-new series is picked up even before anyone opens its page.
func (s *Server) discoverSeries() {
	libs, err := s.libraries(s.cfg.APIToken)
	if err != nil {
		s.workerNote("cannot list libraries: " + err.Error())
		return
	}
	known := map[string]bool{}
	if ids, err := s.store.DB().KnownSeries(); err == nil {
		for _, id := range ids {
			known[id] = true
		}
	}
	added := 0
	for _, lib := range libs {
		if lib.MediaType != "book" {
			continue
		}
		series, err := s.librarySeries(s.cfg.APIToken, lib.ID)
		if err != nil {
			s.workerNote("cannot list series in " + lib.Name + ": " + err.Error())
			continue
		}
		for _, sr := range series {
			if known[sr.ID] {
				continue
			}
			if err := s.store.DB().EnsureSeries(sr.ID, lib.ID, sr.Name); err != nil {
				continue
			}
			known[sr.ID] = true
			added++
		}
	}
	if added > 0 {
		logf("worker discovered %d new series", added)
	}
}

// refreshDue re-checks series whose data is older than the TTL.
func (s *Server) refreshDue() int {
	ids, err := s.store.DB().SeriesDue(int64(s.cfg.CacheTTL.Seconds()), s.cfg.MaxRefreshPerRun)
	if err != nil {
		s.workerNote("cannot list due series: " + err.Error())
		return 0
	}
	done := 0
	for _, id := range ids {
		unlock := s.lockSeries(id)
		p, err := s.refreshSeries(s.cfg.APIToken, id)
		unlock()
		if err != nil {
			s.store.DB().MarkSeriesError(id, err.Error())
			logf("worker: series %s failed: %v", id, err)
			s.workerNote(err.Error())
		} else {
			s.store.DB().TouchSeries(id)
			done++
			if p != nil && p.Status == "unmatched" {
				logf("worker: series %q has no Audible match", p.SeriesName)
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	return done
}

func (s *Server) workerNote(msg string) {
	s.worker.set(func() { s.worker.lastError = msg })
}
