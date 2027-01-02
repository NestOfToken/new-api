package gemini

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func GeminiTextGenerationHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// 读取响应体
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	logger.LogDebug(c, "Gemini native response body: %s", responseBody)

	// 解析为 Gemini 原生响应格式
	var geminiResponse dto.GeminiChatResponse
	err = decodeGeminiGeneration(responseBody, &geminiResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if apiErr := geminiSafetyError(c, info, responseBody, &geminiResponse); apiErr != nil {
		return nil, apiErr
	}
	info.ObserveResponseModel(ojson.GetBytes(responseBody, "modelVersion").Str)
	var grounding geminiGroundingCounter
	grounding.observe(&geminiResponse)
	grounding.commit(info)
	countGeminiBillableFunctionCalls(info, &geminiResponse)

	if len(geminiResponse.Candidates) == 0 && geminiResponse.PromptFeedback != nil && geminiResponse.PromptFeedback.BlockReason != nil {
		info.PerformanceBusinessRejection = true
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, fmt.Sprintf("gemini_block_reason=%s", *geminiResponse.PromptFeedback.BlockReason))
	}

	// 计算使用量（优先上游 UsageMetadata，缺失时本地估算并保留 Gemini 计费语义）
	usage := buildUsageFromGeminiResponse(c, info, &geminiResponse)
	if usage.BillingUsage != nil && usage.BillingUsage.Estimated && !geminiResponse.HasUsageMetadata {
		responseBody, err = withGeminiUsage(responseBody, usage.BillingUsage.GeminiUsageMetadata)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
	}

	service.IOCopyBytesGracefully(c, resp, responseBody)

	return &usage, nil
}

// Embeddings have input usage only, independent of generation output.
func estimatedEmbeddingUsage(c *gin.Context, info *relaycommon.RelayInfo) *dto.Usage {
	common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
	tokens := info.GetEstimatePromptTokens()
	return &dto.Usage{PromptTokens: tokens, TotalTokens: tokens}
}

func NativeGeminiEmbeddingHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	logger.LogDebug(c, "Gemini native embedding response body: %s", responseBody)

	var metadata *dto.GeminiEmbeddingUsageMetadata
	if info.IsGeminiBatchEmbedding {
		var geminiResponse dto.GeminiBatchEmbeddingResponse
		err = common.Unmarshal(responseBody, &geminiResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		metadata = geminiResponse.UsageMetadata
	} else {
		var geminiResponse dto.GeminiEmbeddingResponse
		err = common.Unmarshal(responseBody, &geminiResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		metadata = geminiResponse.UsageMetadata
	}

	var usage *dto.Usage
	if upstream := metadata.GeminiUsageMetadata(); upstream != nil {
		upstreamUsage := buildUsageFromGeminiMetadata(upstream, info.GetEstimatePromptTokens())
		usage = &upstreamUsage
	} else {
		usage = estimatedEmbeddingUsage(c, info)
	}

	service.IOCopyBytesGracefully(c, resp, responseBody)

	return usage, nil
}

// Patch only usageMetadata so provider extensions and signatures survive unchanged.
func withGeminiUsage(data []byte, metadata *dto.GeminiUsageMetadata) ([]byte, error) {
	raw, err := common.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	// A placeholder can still carry provider extensions such as trafficType.
	if prior := ojson.GetBytes(data, "usageMetadata"); prior.IsObject() && prior.Raw != "{}" {
		var fields map[string]json.RawMessage
		if err := common.UnmarshalJsonStr(prior.Raw, &fields); err != nil {
			return nil, err
		}
		delete(fields, "billing_usage")
		if err := common.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		raw, err = common.Marshal(fields)
		if err != nil {
			return nil, err
		}
	}
	return ojson.SetRawBytes(data, "usageMetadata", raw)
}

func GeminiTextGenerationStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	helper.SetEventStreamHeaders(c)

	// Hold only a terminal frame without usage. A later provider snapshot takes
	// precedence. Otherwise clients stopping at finishReason see the estimate.
	var terminal string
	var receivedUsage bool
	write := func(data string) bool {
		if err := helper.StringData(c, data); err != nil {
			logger.LogError(c, common.LogText("failed to write stream data: %s", err.Error()))
			return false
		}
		info.SendResponseCount++
		return true
	}
	usage, apiErr := geminiStreamHandler(c, info, resp, func(data string, frame *dto.GeminiChatResponse) bool {
		receivedUsage = receivedUsage || frame.HasUsageMetadata
		if terminal != "" {
			// A usage-only placeholder following STOP must not flush the
			// terminal frame before the estimate can be attached.
			if !frame.HasUsageMetadata && len(frame.Candidates) == 0 {
				fields := ojson.Parse(data).Map()
				if value, ok := fields["usageMetadata"]; ok && len(fields) == 1 &&
					(value.Type == ojson.Null || (value.IsObject() && len(value.Map()) == 0)) {
					return true
				}
			}
			pending := terminal
			terminal = ""
			if !write(pending) {
				return false
			}
		}
		if !frame.HasUsageMetadata {
			for _, candidate := range frame.Candidates {
				if reason := candidate.FinishReason; reason != nil && *reason != "" && *reason != "FINISH_REASON_UNSPECIFIED" {
					terminal = data
					return true
				}
			}
		}
		return write(data)
	})
	if apiErr != nil || isGeminiDownstreamStop(c, info) {
		return usage, apiErr
	}
	if !receivedUsage && usage != nil && usage.BillingUsage != nil && usage.BillingUsage.Estimated {
		if terminal == "" {
			// No finishReason was received. Do not invent a successful finish.
			terminal = "{}"
		}
		data, err := withGeminiUsage([]byte(terminal), usage.BillingUsage.GeminiUsageMetadata)
		if err != nil {
			return usage, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		terminal = string(data)
	}
	if terminal != "" {
		write(terminal)
	}
	return usage, apiErr
}
