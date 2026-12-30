package businesscentral

import "time"

// SetRetryUnitForTest shortens the wait between attempts until cleanup runs.
// Tests only.
func SetRetryUnitForTest(cleanup func(func()), d time.Duration) {
	old := retryUnit
	retryUnit = d
	cleanup(func() { retryUnit = old })
}
