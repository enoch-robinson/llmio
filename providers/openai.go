package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type OpenAI struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	Proxy   string `json:"-"`
}

func (o *OpenAI) BuildReq(ctx context.Context, header http.Header, model string, rawBody []byte) (*http.Request, error) {
	return o.buildRequest(ctx, header, model, rawBody, "/chat/completions")
}

type OpenAIDecisions struct{ OpenAI }

func (o *OpenAIDecisions) BuildReq(ctx context.Context, header http.Header, model string, rawBody []byte) (*http.Request, error) {
	return o.buildRequest(ctx, header, model, rawBody, "/decisions")
}

func (o *OpenAI) buildRequest(ctx context.Context, header http.Header, model string, rawBody []byte, endpoint string) (*http.Request, error) {
	body, contentLength, getBody, err := modelBody(rawBody, model)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", o.BaseURL+endpoint, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = contentLength
	req.GetBody = getBody
	if header != nil {
		req.Header = header
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", o.APIKey))

	return req, nil
}

func (o *OpenAI) Models(ctx context.Context) ([]Model, error) {
	// 一次性列表请求:按请求控制超时,而非 Transport 配置
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/models", o.BaseURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", o.APIKey))
	res, err := GetClient(o.Proxy).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status code: %d", res.StatusCode)
	}

	var modelList ModelList
	if err := json.NewDecoder(res.Body).Decode(&modelList); err != nil {
		return nil, err
	}
	return modelList.Data, nil
}
