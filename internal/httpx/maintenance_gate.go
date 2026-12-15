package httpx

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
)

const (
	foregroundBusyWindow     = 150 * time.Millisecond
	foregroundQuietWaitLimit = 750 * time.Millisecond

	// userAsyncWorkerCount is the number of goroutines draining
	// userAsyncQueue. relayWriteSem is sized to match so each worker can
	// run its job's relay-write phase in parallel; if these drift apart
	// the extra workers are decorative.
	userAsyncWorkerCount = 2

	// userAsyncQueueCapacity is the buffered channel depth for
	// userAsyncQueue. Foreground request handlers never block on this
	// channel (see runBackgroundUserAsync); excess work is dropped and
	// re-fired by the next request that observes the missing/stale entry.
	userAsyncQueueCapacity = 64

	userAsyncDropActiveRequestThreshold = 2
	userAsyncDropQueueLenThreshold      = userAsyncQueueCapacity * 3 / 4
)

type maintenanceLane int

type desktopBackgroundMode int32

const (
	desktopBackgroundPaused desktopBackgroundMode = iota
	desktopBackgroundForeground
	desktopBackgroundReduced
)

const (
	maintenanceLaneSeed maintenanceLane = iota
	maintenanceLaneViewer
	maintenanceLaneHydration
	maintenanceLaneTrending
)

// tryRunMaintenanceWork runs fn when no other job holds the lane gate and the
// foreground is not actively serving requests. Skipped ticks increment metrics.
func (s *Server) tryRunMaintenanceWork(lane maintenanceLane, fn func()) {
	if s == nil || fn == nil {
		return
	}
	if !s.backgroundActive.Load() {
		s.metrics.Add("bg.maintenance_paused_shell", 1)
		return
	}
	if s.foregroundBusy() {
		s.metrics.Add("bg.maintenance_deferred_hot", 1)
		return
	}
	gate := s.maintenanceGate(lane)
	if gate == nil || !gate.CompareAndSwap(false, true) {
		s.metrics.Add("bg.maintenance_skipped_busy", 1)
		return
	}
	defer gate.Store(false)
	fn()
}

func (s *Server) desktopBackgroundMode() desktopBackgroundMode {
	if s == nil || !s.runtimeCapabilities().DesktopShell {
		return desktopBackgroundForeground
	}
	return desktopBackgroundMode(s.backgroundMode.Load())
}

func (s *Server) setDesktopBackgroundMode(mode desktopBackgroundMode) desktopBackgroundMode {
	if s == nil {
		return desktopBackgroundPaused
	}
	previous := desktopBackgroundMode(s.backgroundMode.Swap(int32(mode)))
	s.backgroundActive.Store(mode != desktopBackgroundPaused)
	return previous
}

// SetLocalActivityMode lets an in-process UI (such as the terminal client)
// switch background workers between "foreground", "reduced", and "paused".
func (s *Server) SetLocalActivityMode(mode string) {
	if s == nil || !s.runtimeCapabilities().DesktopShell {
		return
	}
	var next desktopBackgroundMode
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "foreground":
		next = desktopBackgroundForeground
	case "reduced":
		next = desktopBackgroundReduced
	case "paused":
		next = desktopBackgroundPaused
	default:
		return
	}
	s.setDesktopBackgroundMode(next)
}

func (s *Server) maintenanceGate(lane maintenanceLane) *atomic.Bool {
	switch lane {
	case maintenanceLaneSeed:
		return &s.maintenanceSeed
	case maintenanceLaneViewer:
		return &s.maintenanceViewer
	case maintenanceLaneHydration:
		return &s.maintenanceHydration
	case maintenanceLaneTrending:
		return &s.maintenanceTrending
	default:
		return nil
	}
}

func (s *Server) foregroundBusy() bool {
	if s == nil {
		return false
	}
	if s.activeRequests.Load() > 0 {
		return true
	}
	last := s.lastRequestAt.Load()
	if last <= 0 {
		return false
	}
	return time.Since(time.Unix(0, last)) < foregroundBusyWindow
}

func (s *Server) waitForForegroundQuiet(ctx context.Context, maxWait time.Duration) {
	if s == nil || !s.foregroundBusy() {
		return
	}
	s.metrics.Add("bg.foreground_wait", 1)
	deadline := time.Now().Add(maxWait)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for s.foregroundBusy() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) runWithRelayWriteBudget(ctx context.Context, kind string, fn func()) {
	if s == nil || fn == nil {
		return
	}
	if ctx == nil {
		ctx = s.ctx
	}
	select {
	case <-ctx.Done():
		s.metrics.Add(kind+".cancelled", 1)
		return
	case s.relayWriteSem <- struct{}{}:
	}
	defer func() { <-s.relayWriteSem }()
	s.waitForForegroundQuiet(ctx, foregroundQuietWaitLimit)
	fn()
}

func (s *Server) runWithInteractiveRelayBudget(ctx context.Context, kind string, fn func()) {
	if s == nil || fn == nil {
		return
	}
	if ctx == nil {
		ctx = s.ctx
	}
	select {
	case <-ctx.Done():
		s.metrics.Add(kind+".cancelled", 1)
		return
	case s.relayWriteSem <- struct{}{}:
	}
	defer func() { <-s.relayWriteSem }()
	fn()
}

// runBackgroundUserAsync enqueues short follow-up work (e.g. guest fragment
// warm) onto a bounded worker queue. The send is strictly non-blocking: if the
// queue is full the job is dropped (and counted) so a slow worker can never
// stall a foreground request handler. Each call site is gated by an
// endRefresh/cache-TTL key, so dropped work is re-fired by the next request
// that observes the missing/stale entry.
func (s *Server) runBackgroundUserAsync(fn func()) bool {
	if s == nil || fn == nil {
		return false
	}
	if !s.backgroundActive.Load() {
		s.metrics.Add("bg.user_async_dropped_shell_paused", 1)
		return false
	}
	if s.activeRequests.Load() >= userAsyncDropActiveRequestThreshold {
		s.metrics.Add("bg.user_async_dropped_foreground_hot", 1)
		return false
	}
	if len(s.userAsyncQueue) >= userAsyncDropQueueLenThreshold {
		s.metrics.Add("bg.user_async_dropped_queue_hot", 1)
		return false
	}
	select {
	case <-s.ctx.Done():
		return false
	default:
	}
	select {
	case s.userAsyncQueue <- fn:
		s.metrics.Add("bg.user_async_enqueued", 1)
		return true
	default:
		s.metrics.Add("bg.user_async_dropped", 1)
		return false
	}
}

func (s *Server) waitForBackgroundActive(ctx context.Context) bool {
	if s == nil || !s.runtimeCapabilities().DesktopShell {
		return true
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for !s.backgroundActive.Load() {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return true
}

func (s *Server) runUserAsyncWorker() {
	if s == nil {
		return
	}
	for {
		select {
		case <-s.ctx.Done():
			return
		case fn := <-s.userAsyncQueue:
			started := time.Now()
			s.runWithRelayWriteBudget(s.ctx, "bg.user_async", fn)
			s.metrics.Observe("bg.user_async_exec", time.Since(started))
		}
	}
}

// BeginForeground reserves foreground priority until the returned function
// is called. Defer it around a single interactive operation, never a UI session.
func (s *Server) BeginForeground() func() {
	s.lastRequestAt.Store(time.Now().UnixNano())
	s.activeRequests.Add(1)
	return func() { s.activeRequests.Add(-1) }
}
