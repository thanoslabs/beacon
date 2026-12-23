package api

import "testing"

// SetBatches changes how many alerts collect reads at once and in how many
// batches, until the test ends.
func SetBatches(t *testing.T, size, count int) {
	oldSize, oldCount := batchSize, maxBatches
	batchSize, maxBatches = size, count
	t.Cleanup(func() { batchSize, maxBatches = oldSize, oldCount })
}
