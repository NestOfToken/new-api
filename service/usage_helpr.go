package service

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
)

//func GetPromptTokens(textRequest dto.GeneralOpenAIRequest, relayMode int) (int, error) {
//	switch relayMode {
//	case constant.RelayModeChatCompletions:
//		return CountTokenMessages(textRequest.Messages, textRequest.Model)
//	case constant.RelayModeCompletions:
//		return CountTokenInput(textRequest.Prompt, textRequest.Model), nil
//	case constant.RelayModeModerations:
//		return CountTokenInput(textRequest.Input, textRequest.Model), nil
//	}
//	return 0, errors.New("unknown relay mode")
//}

func ResponseText2Usage(c *gin.Context, responseText string, modeName string, promptTokens int) *dto.Usage {
	return EstimatedGenerationUsage(c, promptTokens, tokenkit.Estimate(modeName, responseText))
}

// EstimatedGenerationUsage is only for generation without provider usage.
// A reservation or a stream control frame alone is not billable output.
func EstimatedGenerationUsage(c *gin.Context, promptTokens, completionTokens int) *dto.Usage {
	if completionTokens <= 0 {
		return &dto.Usage{}
	}
	if c != nil {
		common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
	}
	return &dto.Usage{
		PromptTokens: promptTokens, CompletionTokens: completionTokens,
		TotalTokens: promptTokens + completionTokens,
	}
}

func ValidUsage(usage *dto.Usage) bool {
	return usage != nil && (usage.PromptTokens != 0 || usage.CompletionTokens != 0)
}
