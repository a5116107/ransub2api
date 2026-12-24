package service

import (
	"encoding/json"
	"regexp"
	"time"
)

var userVisibleErrorTokenPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,96}$`)

var userVisibleErrorTypes = map[string]struct{}{
	"api_error": {}, "authentication_error": {}, "billing_error": {},
	"invalid_request_error": {}, "model_not_found": {}, "rate_limit_error": {},
	"server_error": {}, "subscription_error": {}, "upstream_error": {},
}

var userVisibleErrorCodes = map[string]struct{}{
	"context_length_exceeded": {}, "upstream_failed": {}, "gateway_queue_full": {}, "gateway_concurrency_limit": {},
	"api_key_queue_full": {}, "api_key_queue_timeout": {},
}

// UserErrorRequest 是面向终端用户的"错误请求"精简脱敏视图（白名单）。
// 严禁包含 account / api_key_prefix / upstream_endpoint / user_email 等
// 敏感或内部字段。message 按用户错误类别投影，不透传内部错误文本；key_name
// （用户自有 API Key 名称，KeysView 中本就可见）经产品决策对该用户开放；
// client_ip / user_agent / group_name / request_type / stream 均为该用户
// 自己请求的属性，经产品决策（2026-07-03）开放，
// 与用量明细已向用户展示自身 ip_address/user_agent/分组/类型 的口径对齐；
// error_body 仅在详情接口按归属校验后返回，并仅保留请求错误正文或上游标准码投影。
type UserErrorRequest struct {
	ID              int64     `json:"id"`
	CreatedAt       time.Time `json:"created_at"`
	Model           string    `json:"model"`
	InboundEndpoint string    `json:"inbound_endpoint"`
	StatusCode      int       `json:"status_code"`
	Category        string    `json:"category"`
	Platform        string    `json:"platform"`
	Message         string    `json:"message"`
	KeyName         string    `json:"key_name"`
	KeyDeleted      bool      `json:"key_deleted"`
	ClientIP        string    `json:"client_ip,omitempty"`
	GroupName       string    `json:"group_name,omitempty"`
	RequestType     *int16    `json:"request_type,omitempty"`
	Stream          bool      `json:"stream"`
	UserAgent       string    `json:"user_agent,omitempty"`
}

// UserErrorRequestList 是用户错误请求分页结果。
type UserErrorRequestList struct {
	Items    []*UserErrorRequest `json:"items"`
	Total    int                 `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

// MapUserErrorCategory 把后端 error_phase + error_type 映射为用户侧粗分类码。
// 返回的是稳定的分类 code（前端做 i18n），不是展示文案。
func MapUserErrorCategory(phase, errType string) string {
	if errType == "transport_error" {
		return "transport_error"
	}
	switch phase {
	case "auth":
		return "auth"
	case "routing":
		return "service_unavailable"
	case "account_auth", "upstream", "network":
		return "upstream"
	case "internal":
		return "internal"
	case "request":
		switch errType {
		case "rate_limit_error":
			return "rate_limit"
		case "billing_error", "subscription_error":
			return "quota"
		case "invalid_request_error", "model_not_found":
			return "invalid_request"
		case "cyber_policy":
			return "cyber"
		}
	}
	return "other"
}

// CategoryToFilter 把用户侧分类码反向映射为后端过滤条件（plain ANY）。
// 未知分类返回两个空切片（即不施加分类过滤）。
// 注意："other" 与未知分类都走 default 返回空切片——"other" 无对应的 phase/type 组合，无法精确反查，因此等价于不过滤。
func CategoryToFilter(category string) (phases []string, errorTypes []string) {
	switch category {
	case "transport_error":
		return nil, []string{"transport_error"}
	case "auth":
		return []string{"auth"}, nil
	case "service_unavailable":
		return []string{"routing"}, nil
	case "upstream":
		return []string{"account_auth", "upstream", "network"}, nil
	case "internal":
		return []string{"internal"}, nil
	case "rate_limit":
		return nil, []string{"rate_limit_error"}
	case "quota":
		return nil, []string{"billing_error", "subscription_error"}
	case "invalid_request":
		return []string{"request"}, []string{"invalid_request_error", "model_not_found"}
	case "cyber":
		return []string{"request"}, []string{"cyber_policy"}
	default:
		return nil, nil
	}
}

// ToUserErrorRequest 把内部 OpsErrorLog 裁剪为用户安全视图。
func ToUserErrorRequest(e *OpsErrorLog) *UserErrorRequest {
	if e == nil {
		return nil
	}
	model := e.RequestedModel
	if model == "" {
		model = e.Model
	}
	clientIP := ""
	if e.ClientIP != nil {
		clientIP = *e.ClientIP
	}
	message := userFacingErrorMessage(e)
	return &UserErrorRequest{
		ID:              e.ID,
		CreatedAt:       e.CreatedAt,
		Model:           model,
		InboundEndpoint: e.InboundEndpoint,
		StatusCode:      e.StatusCode,
		Category:        MapUserErrorCategory(e.Phase, e.Type),
		Platform:        e.Platform,
		Message:         message,
		KeyName:         e.APIKeyName,
		KeyDeleted:      e.APIKeyDeleted,
		ClientIP:        clientIP,
		GroupName:       e.GroupName,
		RequestType:     e.RequestType,
		Stream:          e.Stream,
		UserAgent:       e.UserAgent,
	}
}

// UserErrorRequestDetail 是错误请求详情的脱敏视图(点击单行查看)。
// 在 UserErrorRequest 基础上为请求错误保留正文，其他类别仅返回安全的标准码投影；
// 上游原始响应只供管理员诊断使用。
type UserErrorRequestDetail struct {
	ResetReason string `json:"reset_reason,omitempty"`
	UserErrorRequest
	ErrorBody string `json:"error_body"`
}

// ToUserErrorRequestDetail 把内部 OpsErrorLogDetail 裁剪为用户安全详情视图。
func ToUserErrorRequestDetail(e *OpsErrorLogDetail) *UserErrorRequestDetail {
	if e == nil {
		return nil
	}
	base := ToUserErrorRequest(&e.OpsErrorLog)
	if e.Type == "transport_error" {
		var envelope struct {
			Error struct {
				ResetReason string `json:"reset_reason"`
				Code        string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal([]byte(e.ErrorBody), &envelope)
		reason := safeHTTP2ResetReason(envelope.Error.ResetReason)
		failure := &OpsTransportFailure{ResetReason: reason, Code: envelope.Error.Code}
		fields := failure.ErrorFields()
		if fields["code"] != OpenAIUpstreamHTTP2StreamErrorCode {
			reason, failure.ResetReason = "", ""
		}
		base.Message, _ = fields["message"].(string)
		body, _ := json.Marshal(map[string]any{"error": fields})
		return &UserErrorRequestDetail{UserErrorRequest: *base, ErrorBody: string(body), ResetReason: reason}
	}
	if e.Phase == "request" && e.Owner == "client" && e.Source == "client_request" {
		return &UserErrorRequestDetail{UserErrorRequest: *base, ErrorBody: safeUserClientRequestErrorBody(e.Type, base.Message)}
	}
	return &UserErrorRequestDetail{
		UserErrorRequest: *base,
		ErrorBody:        safeUserUpstreamErrorBody(e.ErrorBody),
	}
}

func safeUserClientRequestErrorBody(errorType, message string) string {
	errorType = safeUserErrorToken(errorType, userVisibleErrorTypes)
	if errorType == "" {
		return ""
	}
	body, err := json.Marshal(map[string]any{"error": map[string]string{"type": errorType, "message": message}})
	if err != nil {
		return ""
	}
	return string(body)
}

func safeUserUpstreamErrorBody(raw string) string {
	var payload struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ""
	}
	errorType := safeUserErrorToken(payload.Error.Type, userVisibleErrorTypes)
	code := safeUserErrorToken(payload.Error.Code, userVisibleErrorCodes)
	if errorType == "" && code == "" {
		return ""
	}
	errorFields := map[string]string{"message": "The service could not complete the request."}
	if errorType != "" {
		errorFields["type"] = errorType
	}
	if code != "" {
		errorFields["code"] = code
	}
	body, err := json.Marshal(map[string]any{"error": errorFields})
	if err != nil {
		return ""
	}
	return string(body)
}

func safeUserErrorToken(value string, allowed map[string]struct{}) string {
	if !userVisibleErrorTokenPattern.MatchString(value) {
		return ""
	}
	if _, ok := allowed[value]; !ok {
		return ""
	}
	return value
}

func userFacingErrorMessage(e *OpsErrorLog) string {
	if e == nil {
		return ""
	}
	if e.Type == "transport_error" {
		return "Upstream response transport was interrupted. Content may be incomplete. Do not automatically retry the same request."
	}
	if e.Owner == "provider" || e.Source == "upstream_http" || e.Source == "upstream_transport" {
		return "The service could not complete the request."
	}
	switch e.Phase {
	case "routing":
		return "No eligible service is currently available."
	case "internal":
		return "An internal error occurred while processing the request."
	case "account_auth", "upstream", "network":
		return "The service could not complete the request."
	case "request", "auth":
		return safeUserRequestErrorMessage(e)
	default:
		return "The service could not complete the request."
	}
}

func safeUserRequestErrorMessage(e *OpsErrorLog) string {
	if e == nil {
		return "The service could not complete the request."
	}
	switch e.Type {
	case "rate_limit_error":
		return "The request was rate limited."
	case "billing_error", "subscription_error":
		return "The account or subscription cannot process this request."
	case "invalid_request_error", "model_not_found":
		return "The request is invalid or the requested model is unavailable."
	case "authentication_error":
		return "Authentication failed. Check the API key and permissions."
	case "cyber_policy":
		return "The request was blocked by the configured safety policy."
	default:
		return "The service could not complete the request."
	}
}
