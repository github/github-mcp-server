package oauth

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsPodmanContainer_PodmanEnvironmentVariable(t *testing.T) {
	t.Setenv("container", "podman")

	assert.True(t, isPodmanContainer())
}

func TestIsPodmanContainer_ContainerEnvironmentFile(t *testing.T) {
	t.Setenv("container", "")

	path := filepath.Join(t.TempDir(), "containerenv")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	original := podmanEnvPath
	podmanEnvPath = path
	t.Cleanup(func() { podmanEnvPath = original })

	assert.True(t, isPodmanContainer())
}

func TestIsPodmanContainer_NoMarkers(t *testing.T) {
	t.Setenv("container", "")

	original := podmanEnvPath
	podmanEnvPath = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { podmanEnvPath = original })

	assert.False(t, isPodmanContainer())
}

func TestIsRunningInDocker_PodmanOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("container detection is Linux-only")
	}

	t.Setenv("container", "podman")

	assert.True(t, isRunningInDocker())
}
