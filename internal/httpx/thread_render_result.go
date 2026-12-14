package httpx

type ThreadRenderStatus string

const (
	ThreadRenderReady     ThreadRenderStatus = "ready"
	ThreadRenderPartial   ThreadRenderStatus = "partial"
	ThreadRenderNotFound  ThreadRenderStatus = "not_found"
	ThreadRenderRetryable ThreadRenderStatus = "retryable"
)

// ThreadRenderResult pairs the assembled conversation with its completeness
// status for both in-process readers and HTTP handlers.
type ThreadRenderResult struct {
	Status     ThreadRenderStatus
	Data       ThreadPageData
	Refreshing bool // Background work may supply more context for the next read.
}

func (r ThreadRenderResult) Ready() bool { return r.Status == ThreadRenderReady }
