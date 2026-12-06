package translations

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// concurrencyTestKey returns one shared key for even i and a key of its own for odd i.
func concurrencyTestKey(i int) string {
	if i%2 == 0 {
		return "CONCURRENCY_TEST_SHARED_KEY"
	}
	return fmt.Sprintf("CONCURRENCY_TEST_KEY_%d", i)
}

func TestTranslationHelperConcurrentUse(t *testing.T) {
	t.Chdir(t.TempDir())
	translate, dump := TranslationHelper()

	const goroutines = 64
	got := make([]string, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			key := concurrencyTestKey(i)
			got[i] = translate(key, "default "+key)
		})
		if i%8 == 0 {
			wg.Go(dump)
		}
	}
	wg.Wait()

	want := make(map[string]string, goroutines)
	for i := range goroutines {
		key := concurrencyTestKey(i)
		want[key] = "default " + key
		assert.Equal(t, want[key], got[i])
	}

	dump()
	data, err := os.ReadFile("github-mcp-server-config.json")
	require.NoError(t, err)
	var dumped map[string]string
	require.NoError(t, json.Unmarshal(data, &dumped))
	assert.Equal(t, want, dumped)
}
