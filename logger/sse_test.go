package logger

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSSEOnlyCapture(t *testing.T) {
	dir := t.TempDir()
	oldDir, oldOptions, oldLog := *common.LogDir, common.OptionMap, sseFiles
	*common.LogDir = dir
	common.OptionMap = map[string]string{}
	sseFiles = &sseLog{}
	t.Cleanup(func() {
		CloseSSELog()
		*common.LogDir, common.OptionMap, sseFiles = oldDir, oldOptions, oldLog
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/chat?secret=excluded", strings.NewReader("excluded-prompt"))
	c.Request.Header.Set("Authorization", "excluded-header")
	c.Set(common.RequestIdKey, "platform-id")
	c.Set(common.UpstreamRequestIdKey, "upstream-id")
	c.Set(string(constant.ContextKeyChannelId), 120)
	require.Nil(t, NewSSECapture(c, "downstream"))
	common.OptionMap["SSEDebugEnabled"] = "true"
	const safety = "data: {\"finishReason\":\"SAFETY\"}"
	const payload = ": ping\r\n\r\n" + safety + "\n\ndata: [DONE]"
	resp := &http.Response{Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(payload)))}
	CaptureUpstreamSSE(c, resp)
	CaptureUpstreamSSE(c, resp)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, payload, string(raw))
	require.NoError(t, resp.Body.Close())
	down := NewSSECapture(c, "downstream")
	require.NotNil(t, down)
	down.Observe("{\"error\":\"excluded-http-body\"}\n\nda")
	down.Observe("ta: {\"finish_reason\":\"SAFETY\"}\n\ndata: [DONE]\n\n")
	down.Observe("data: " + strings.Repeat("a", sseLineLimit) + "\n: next\n\n")
	common.OptionMap["SSEDebugEnabled"] = "false"
	require.Nil(t, NewSSECapture(c, "upstream"))
	CloseSSELog()
	paths, err := filepath.Glob(filepath.Join(dir, "sse-*.log"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	st, err := os.Stat(paths[0])
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Zero(t, st.Mode().Perm()&0077)
	}
	data, err := os.ReadFile(paths[0])
	require.NoError(t, err)
	assert.NotContains(t, string(data), "excluded")
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 7)
	var records []sseRecord
	for i, line := range lines {
		var r sseRecord
		require.NoError(t, common.UnmarshalJsonStr(line, &r))
		assert.Equal(t, "platform-id", r.Request)
		assert.Equal(t, 120, r.Channel)
		if i < 3 {
			assert.Equal(t, "upstream", r.Direction)
			assert.Equal(t, "upstream-id", r.Upstream)
		} else {
			assert.Equal(t, "downstream", r.Direction)
		}
		records = append(records, r)
	}
	assert.Equal(t, ": ping", records[0].Line)
	assert.Equal(t, safety, records[1].Line)
	assert.Equal(t, "data: [DONE]", records[2].Line)
	assert.Equal(t, "data: {\"finish_reason\":\"SAFETY\"}", records[3].Line)
	assert.Equal(t, "data: [DONE]", records[4].Line)
	assert.True(t, records[5].Truncated)
	assert.Equal(t, ": next", records[6].Line)
	assert.False(t, records[6].Truncated)
}
