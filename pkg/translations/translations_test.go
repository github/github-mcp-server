package translations

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

// concurrencyTestKey returns one shared key for even i and a key of its own for odd i.
func concurrencyTestKey(i int) string {
	if i%2 == 0 {
		return "CONCURRENCY_TEST_SHARED_KEY"
	}
	return fmt.Sprintf("CONCURRENCY_TEST_KEY_%d", i)
}

func TestTranslationHelperConcurrentUse(t *testing.T) {
	translate, _ := TranslationHelper()

	const goroutines = 64
	got := make([]string, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			key := concurrencyTestKey(i)
			got[i] = translate(key, "default "+key)
		})
	}
	wg.Wait()

	for i := range goroutines {
		key := concurrencyTestKey(i)
		assert.Equal(t, "default "+key, got[i])
	}
}
