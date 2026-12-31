// model-check makes one small paid request and prints metadata only.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"info-radar/internal/model"
	"os"
	"time"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	client := model.NewDeepSeek(os.Getenv("DEEPSEEK_API_KEY_FILE"), os.Getenv("DEEPSEEK_MODEL"))
	result, err := client.Complete(ctx, `连通性验证：返回 JSON 对象 {"ok":true}。`, map[string]string{"task": "connectivity check"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var output struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(result.Content, &output) != nil || !output.OK {
		fmt.Fprintln(os.Stderr, "unexpected response shape")
		os.Exit(1)
	}
	json.NewEncoder(os.Stdout).Encode(struct {
		OK      bool         `json:"ok"`
		Model   string       `json:"model"`
		Usage   *model.Usage `json:"usage"`
		Latency int64        `json:"latency_ms"`
	}{true, result.Model, result.Usage, result.Latency.Milliseconds()})
}
