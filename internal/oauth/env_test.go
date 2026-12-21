package oauth

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContainerMarkersPresent(t *testing.T) {
	tests := []struct {
		name         string
		files        map[string]string
		containerEnv string
		present      bool
	}{
		{
			name: "no markers",
		},
		{
			name:    "Docker environment marker",
			files:   map[string]string{".dockerenv": ""},
			present: true,
		},
		{
			name:    "Podman environment marker",
			files:   map[string]string{filepath.Join("run", ".containerenv"): ""},
			present: true,
		},
		{
			name:         "Podman environment variable",
			containerEnv: "podman",
			present:      true,
		},
		{
			name:    "Docker cgroup",
			files:   map[string]string{filepath.Join("proc", "1", "cgroup"): "12:devices:/docker/container-id\n"},
			present: true,
		},
		{
			name:    "containerd cgroup",
			files:   map[string]string{filepath.Join("proc", "1", "cgroup"): "0::/containerd/container-id\n"},
			present: true,
		},
		{
			name:  "cgroup v2 root",
			files: map[string]string{filepath.Join("proc", "1", "cgroup"): "0::/\n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("container", tt.containerEnv)
			root := t.TempDir()
			for name, contents := range tt.files {
				path := filepath.Join(root, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
				require.FileExists(t, path)
			}

			assert.Equal(t, tt.present, containerMarkersPresent(root))
		})
	}
}
