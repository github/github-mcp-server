package github

import (
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/http/transport"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadAttachmentSchema(t *testing.T) {
	t.Parallel()
	tool := UploadAttachment(translations.NullTranslationHelper).Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))
}

func TestUploadAttachment(t *testing.T) {
	t.Parallel()
	const assetURL = "https://github.com/user-attachments/assets/12345678-1234-4321-8765-123456789abc"
	file := []byte("\x00\x00\x00\x18ftypmp42test")
	for _, tc := range []struct {
		name, repoResponse, uploadResponse, wantError string
		status                                        int
	}{
		{"native URL", `{"id":63,"permissions":{"push":true}}`, `{"url":"` + assetURL + `"}`, "", http.StatusCreated},
		{"permission denied", `{"id":63,"permissions":{"push":false}}`, "", "requires repository write access", 0},
		{"credential rejected", `{"id":63}`, `{}`, "HTTP 404", http.StatusNotFound},
		{"redirect refused", `{"id":63}`, `{}`, "HTTP 307", http.StatusTemporaryRedirect},
		{"foreign URL", `{"id":63}`, `{"url":"https://example.com/media.mp4"}`, "native attachment URL", http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpClient, mock := NewMockHTTPClient()
			httpClient.Transport = &transport.BearerAuthTransport{
				Transport: mock, Token: "test-token", AllowedHosts: []string{"api.github.com", "uploads.github.com"},
			}
			mock.OnRequest(http.MethodGet, "/repos/owner/repo", func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.repoResponse)
			})
			if tc.status != 0 {
				mock.OnRequest(http.MethodPost, "/user-attachments/assets", func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "uploads.github.com", r.URL.Host)
					assert.Equal(t, "token test-token", r.Header.Get("Authorization"))
					assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
					assert.Equal(t, "demo.mp4", r.URL.Query().Get("name"))
					assert.Equal(t, "video/mp4", r.URL.Query().Get("content_type"))
					assert.Equal(t, "63", r.URL.Query().Get("repository_id"))
					assert.Equal(t, int64(len(file)), r.ContentLength)
					data, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.Equal(t, file, data)
					if tc.status == http.StatusTemporaryRedirect {
						w.Header().Set("Location", "https://example.com/upload")
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.uploadResponse)
				})
			}
			deps := BaseDeps{Client: mustNewGHClient(t, httpClient)}
			request := createMCPRequest(map[string]any{
				"owner": "owner", "repo": "repo", "filename": "demo.mp4", "content_base64": base64.StdEncoding.EncodeToString(file),
			})
			tool := UploadAttachment(translations.NullTranslationHelper)
			result, err := tool.Handler(deps)(ContextWithDeps(t.Context(), deps), &request)
			require.NoError(t, err)
			if tc.wantError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.wantError)
				return
			}
			require.False(t, result.IsError)
			assert.JSONEq(t, `{"url":"`+assetURL+`"}`, getTextResult(t, result).Text)
		})
	}
}

func TestDecodeAttachment(t *testing.T) {
	t.Parallel()
	png := "\x89PNG\r\n\x1a\n"
	_, media, err := decodeAttachment("screenshot.PNG", base64.StdEncoding.EncodeToString([]byte(png)))
	require.NoError(t, err)
	assert.Equal(t, "image/png", media)

	video := make([]byte, maxAttachmentBytes)
	copy(video, "\x00\x00\x00\x18ftypmp42")
	decoded, media, err := decodeAttachment("clip.mp4", base64.StdEncoding.EncodeToString(video))
	require.NoError(t, err)
	assert.Len(t, decoded, maxAttachmentBytes)
	assert.Equal(t, "video/mp4", media)

	for _, tc := range []struct{ filename, base64, wantError string }{
		{"../clip.mp4", "", "single file name"},
		{"clip.exe", "", "extension"},
		{"clip.mp4", "@@@", "valid standard base64"},
		{"clip.mp4", "AAAA", "do not match"},
		{"clip.mp4", strings.Repeat("A", base64.StdEncoding.EncodedLen(maxAttachmentBytes)+4), "limited to 3.75 MB"},
	} {
		_, _, err := decodeAttachment(tc.filename, tc.base64)
		require.ErrorContains(t, err, tc.wantError)
	}
}
