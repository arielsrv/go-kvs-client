package dynamodb

import "time"

// Expired exposes expired to tests.
var Expired = expired

// SetBatchRetryBaseDelay shortens the retry backoff for tests and returns a
// function that restores it.
func SetBatchRetryBaseDelay(delay time.Duration) func() {
	prev := batchRetryBaseDelay
	batchRetryBaseDelay = delay

	return func() { batchRetryBaseDelay = prev }
}
