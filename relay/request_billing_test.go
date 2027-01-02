package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/gemini"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiSafetyFailure(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })

	for _, reason := range []string{"SAFETY", "PROHIBITED_CONTENT"} {
		t.Run(reason, func(t *testing.T) {
			testGeminiSafetyFailure(t, reason)
		})
	}
}

func testGeminiSafetyFailure(t *testing.T, reason string) {
	t.Helper()
	const partial = `data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}],"usageMetadata":{"trafficType":"ON_DEMAND"}}` + "\n\n"
	failure := `{"error":{"message":"` + reason + `","type":"upstream_error","param":"","code":400}}`
	finish := `{"candidates":[{"finishReason":"` + reason + `"}],"usageMetadata":{"promptTokenCount":92,"candidatesTokenCount":4,"totalTokenCount":96}}`
	blocked := `{"promptFeedback":{"blockReason":"` + reason + `"}}`
	for _, endpoint := range []struct {
		format types.RelayFormat
		mode   int
		path   string
	}{
		{types.RelayFormatGemini, relayconstant.RelayModeGemini, "/v1beta/models/gemini-4-argon:streamGenerateContent"},
		{types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions, "/v1/chat/completions"},
		{types.RelayFormatOpenAIResponses, relayconstant.RelayModeResponses, "/v1/responses"},
	} {
		for _, tc := range []struct {
			name            string
			wire            string
			stream, started bool
		}{
			{"error before DONE", partial + "data: " + failure + "\n\ndata: [DONE]\n\n", true, true},
			{"error at EOF", partial + "data: " + failure + "\n\n", true, true},
			{"finish with usage", partial + "data: " + finish + "\n\n", true, true},
			{"finish without usage", partial + `data: {"candidates":[{"finishReason":"` + reason + `"}]}` + "\n\n", true, true},
			{"first frame blocked", "data: " + blocked + "\n\n", true, false},
			{"first frame error", "data: " + failure + "\n\n", true, false},
			{"nonstream", finish, false, false},
		} {
			t.Run(string(endpoint.format)+"/"+tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, endpoint.path, nil)
				reservation := &recordedSettlement{}
				info := &relaycommon.RelayInfo{
					RelayMode: endpoint.mode, RelayFormat: endpoint.format, RequestURLPath: endpoint.path,
					DisablePing: true, IsStream: tc.stream, ShouldIncludeUsage: true, Billing: reservation,
					ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gemini-4-argon"},
				}
				info.SetEstimatePromptTokens(92)
				usage, apiErr := (&gemini.Adaptor{}).DoResponse(c, &http.Response{
					Body: io.NopCloser(strings.NewReader(tc.wire)), StatusCode: http.StatusOK,
				}, info)
				require.NotNil(t, apiErr)
				assert.Nil(t, usage)
				assert.True(t, types.IsSkipRetryError(apiErr))
				assert.False(t, common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens))
				assert.Equal(t, "stop", service.DecideRelayRetry(c, apiErr, 3).Action)
				apiErr = RefundFailedRequestBilling(c, info, apiErr)
				assert.True(t, reservation.refunded)
				assert.Empty(t, reservation.settled)
				require.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
				assert.Equal(t, reason, apiErr.ToOpenAIError().Message)
				assert.Equal(t, "gemini_block_reason="+reason, common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
				assert.Equal(t, 400, apiErr.ToOpenAIError().Code)
				if tc.stream {
					assert.True(t, info.StreamStatus.ResponseFailed())
				}
				require.Equal(t, tc.started, c.Writer.Written())
				if !tc.started {
					assert.Empty(t, w.Body.String())
					return
				}
				helper.StreamErrorData(c, endpoint.format, apiErr)
				body := w.Body.String()
				assert.Contains(t, body, "partial")
				assert.NotContains(t, body, `"finish_reason":"stop"`)
				assert.NotContains(t, body, `"total_tokens":96`)
				assert.NotContains(t, body, `"promptTokenCount"`)
				assert.Contains(t, body, `"message":"`+reason+`"`)
				if endpoint.format == types.RelayFormatOpenAIResponses {
					assert.Contains(t, body, "event: response.failed")
					assert.NotContains(t, body, "event: response.completed")
					assert.NotContains(t, body, "[DONE]")
					return
				}
				assert.Equal(t, 1, strings.Count(body, `"error":`))
				assert.Contains(t, body, `"code":400`)
				assert.NotContains(t, body, `"usage":{`)
				assert.Equal(t, endpoint.format == types.RelayFormatOpenAI, strings.Contains(body, "[DONE]"))
			})
		}
	}
}

// A stream the upstream ends without a single event is refunded only on a
// channel that does not charge such failures, and it is logged even with
// error logs off.
func TestWaiveEmptyStreamFailure(t *testing.T) {
	require.NoError(t, i18n.Init())
	database := setupRelayChannelDB(t)
	require.NoError(t, database.AutoMigrate(&model.Log{}, &model.User{}))
	previousLogDB, previousRedis := model.LOG_DB, common.RedisEnabled
	previousErrorLog, previousTimeout := constant.ErrorLogEnabled, constant.StreamingTimeout
	model.LOG_DB, common.RedisEnabled = database, false
	constant.ErrorLogEnabled, constant.StreamingTimeout = false, 30
	t.Cleanup(func() {
		model.LOG_DB, common.RedisEnabled = previousLogDB, previousRedis
		constant.ErrorLogEnabled, constant.StreamingTimeout = previousErrorLog, previousTimeout
	})

	stream := func(body string, noCharge bool) (*gin.Context, *relaycommon.RelayInfo) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
		info.ChannelSetting.NoChargeEmptyFailure = noCharge
		helper.StreamScannerHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader(body))}, info, func(string, *helper.StreamResult) {})
		return c, info
	}

	t.Run("no-charge channel fails with the upstream message and logs it", func(t *testing.T) {
		c, info := stream(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n", true)

		apiErr := WaiveEmptyStreamFailure(c, info)

		require.NotNil(t, apiErr)
		assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
		assert.Equal(t, types.ErrorCodeEmptyResponse, apiErr.GetErrorCode())
		assert.Contains(t, apiErr.Error(), "Overloaded")
		assert.False(t, types.IsSkipRetryError(apiErr), "nothing reached the client, so another channel may answer")
		service.RecordRelayErrorLog(c, 1, apiErr, info)
		var log model.Log
		require.NoError(t, database.Where("type = ?", model.LogTypeError).Last(&log).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		assert.Equal(t, true, other["empty_failure"])
	})

	t.Run("charging channel settles as before with the log marked", func(t *testing.T) {
		c, info := stream("", false)

		assert.Nil(t, WaiveEmptyStreamFailure(c, info))
		other := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 0, 0, 1).Snapshot()
		assert.Equal(t, true, other["empty_failure"])
		assert.Equal(t, "error", other["stream_status"].(map[string]any)["status"])
	})

	t.Run("stream with an event is charged", func(t *testing.T) {
		c, info := stream("data: {\"type\":\"message_start\"}\n", true)

		assert.Nil(t, WaiveEmptyStreamFailure(c, info))
	})

	t.Run("final chunk already sent to the client stops retries", func(t *testing.T) {
		c, info := stream("", true)
		helper.Done(c)

		apiErr := WaiveEmptyStreamFailure(c, info)

		require.NotNil(t, apiErr)
		assert.True(t, types.IsSkipRetryError(apiErr))
	})
}
