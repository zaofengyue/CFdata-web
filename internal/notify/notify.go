package notify

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cfdata/internal/config"
	"cfdata/internal/probe"
)

// ExportArtifact 保存导出生成的文件文本与路径
type ExportArtifact struct {
	BestIPText  string
	DetailText  string
	BestIPPath  string
	DetailPath  string
	CSVPath     string
	ExportCount int
}

// BuildExportData 在内存中构建 best_ip.txt、best_detail.txt 与带 UTF-8 BOM 的 result.csv 内容
func BuildExportData(results []probe.DetailResult, topN int) (bestIPText, detailText string, csvBytes []byte, exportCount int) {
	limit := len(results)
	if topN > 0 && topN < limit {
		limit = topN
	}

	var ipSB strings.Builder
	for i := 0; i < limit; i++ {
		r := results[i]
		ipSB.WriteString(net.JoinHostPort(r.IP, strconv.Itoa(r.Port)))
		ipSB.WriteByte('\n')
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	var detailSB strings.Builder
	detailSB.WriteString(fmt.Sprintf("# CFdata-Web 优选结果 | 更新时间: %s | 节点数: %d\n", nowStr, len(results)))
	for _, r := range results {
		addr := net.JoinHostPort(r.IP, strconv.Itoa(r.Port))
		loc := r.DataCenter
		if r.Country != "" {
			loc = fmt.Sprintf("%s/%s", r.Country, r.DataCenter)
		}
		if r.AvgSpeed > 0 {
			detailSB.WriteString(fmt.Sprintf("%s | 均速 %.2f MB/s (峰值 %.2f MB/s) | 平均 %.1fms | 丢包 %.1f%% | 抖动 %.1fms | %s\n",
				addr, r.AvgSpeed, r.PeakSpeed, r.AvgMS, r.LossRate, r.JitterMS, loc))
		} else {
			detailSB.WriteString(fmt.Sprintf("%s | 平均 %.1fms | 丢包 %.1f%% | 抖动 %.1fms | %s\n",
				addr, r.AvgMS, r.LossRate, r.JitterMS, loc))
		}
	}

	var csvBuf bytes.Buffer
	csvBuf.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM 方便 Windows Excel 直接打开
	cw := csv.NewWriter(&csvBuf)
	_ = cw.Write([]string{"IP地址", "端口", "机房", "国家", "地区", "城市", "丢包率(%)", "最小延迟(ms)", "平均延迟(ms)", "最大延迟(ms)", "抖动(ms)", "平均速度(MB/s)", "峰值速度(MB/s)"})
	for _, r := range results {
		_ = cw.Write([]string{
			r.IP,
			strconv.Itoa(r.Port),
			r.DataCenter,
			r.Country,
			r.Region,
			r.City,
			fmt.Sprintf("%.1f", r.LossRate),
			fmt.Sprintf("%.1f", r.MinMS),
			fmt.Sprintf("%.1f", r.AvgMS),
			fmt.Sprintf("%.1f", r.MaxMS),
			fmt.Sprintf("%.1f", r.JitterMS),
			fmt.Sprintf("%.2f", r.AvgSpeed),
			fmt.Sprintf("%.2f", r.PeakSpeed),
		})
	}
	cw.Flush()

	return ipSB.String(), detailSB.String(), csvBuf.Bytes(), limit
}

// ExportResults 生成 best_ip.txt、best_detail.txt 与带 UTF-8 BOM 的 result.csv
func ExportResults(dir string, results []probe.DetailResult, topN int) (ExportArtifact, error) {
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return ExportArtifact{}, err
		}
	}

	bestIPText, detailText, csvBytes, limit := BuildExportData(results, topN)

	bestIPPath := filepath.Join(dir, "best_ip.txt")
	detailPath := filepath.Join(dir, "best_detail.txt")
	csvPath := filepath.Join(dir, "result.csv")

	if err := os.WriteFile(bestIPPath, []byte(bestIPText), 0644); err != nil {
		return ExportArtifact{}, err
	}
	if err := os.WriteFile(detailPath, []byte(detailText), 0644); err != nil {
		return ExportArtifact{}, err
	}
	if err := os.WriteFile(csvPath, csvBytes, 0644); err != nil {
		return ExportArtifact{}, err
	}

	return ExportArtifact{
		BestIPText:  bestIPText,
		DetailText:  detailText,
		BestIPPath:  bestIPPath,
		DetailPath:  detailPath,
		CSVPath:     csvPath,
		ExportCount: limit,
	}, nil
}

const lastResultsFile = "last_results.json"

// SaveLastResults 将最近一次优选明细保存至数据目录，便于重启后恢复展示与推送
func SaveLastResults(dir string, results []probe.DetailResult) error {
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	if results == nil {
		results = []probe.DetailResult{}
	}
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, lastResultsFile), data, 0644)
}

// LoadLastResults 从数据目录读取最近一次保存的优选明细
func LoadLastResults(dir string) []probe.DetailResult {
	raw, err := os.ReadFile(filepath.Join(dir, lastResultsFile))
	if err != nil || len(raw) == 0 {
		return nil
	}
	var list []probe.DetailResult
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	return list
}

// GistResult 记录 Gist 上传返回的快照与直链信息
type GistResult struct {
	GistID      string
	RevisionURL string
	RawURL      string
}

// UploadGist 将 best_ip.txt 和 best_detail.txt 上传至 GitHub Gist，并定位本次提交快照 URL
func UploadGist(ctx context.Context, token, gistID, bestIPText, detailText, nowStr string) (GistResult, error) {
	token = strings.TrimSpace(token)
	gistID = strings.TrimSpace(gistID)
	if token == "" {
		return GistResult{}, fmt.Errorf("未配置 Gist Token")
	}

	payload := map[string]any{
		"description": fmt.Sprintf("CFdata-Web 优选节点 (%s)", nowStr),
		"public":      false,
		"files": map[string]any{
			"best_ip.txt":     map[string]string{"content": bestIPText},
			"best_detail.txt": map[string]string{"content": detailText},
		},
	}

	method := http.MethodPost
	apiURL := "https://api.github.com/gists"
	if gistID != "" {
		method = http.MethodPatch
		apiURL = "https://api.github.com/gists/" + gistID
	}

	headers := map[string]string{
		"Authorization":        "Bearer " + token,
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
	}

	status, body, err := doJSONRequest(ctx, method, apiURL, payload, headers, 25*time.Second)
	if err != nil {
		return GistResult{}, err
	}
	if status < 200 || status >= 300 {
		return GistResult{}, fmt.Errorf("Gist API HTTP %d: %s", status, truncateStr(string(body), 200))
	}

	var resp struct {
		ID      string `json:"id"`
		HTMLURL string `json:"html_url"`
		Owner   struct {
			Login string `json:"login"`
		} `json:"owner"`
		History []struct {
			Version string `json:"version"`
		} `json:"history"`
		Files map[string]struct {
			RawURL string `json:"raw_url"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return GistResult{}, err
	}

	revSHA := ""
	if len(resp.History) > 0 {
		revSHA = strings.TrimSpace(resp.History[0].Version)
	}
	fileRaw := resp.Files["best_ip.txt"].RawURL
	if revSHA == "" && strings.Contains(fileRaw, "/raw/") {
		seg := strings.SplitN(strings.SplitN(fileRaw, "/raw/", 2)[1], "/", 2)[0]
		if len(seg) >= 7 && seg != "best_ip.txt" {
			revSHA = seg
		}
	}

	revURL := resp.HTMLURL
	if resp.HTMLURL != "" && revSHA != "" {
		revURL = strings.TrimRight(resp.HTMLURL, "/") + "/" + revSHA
	}

	rawURL := fileRaw
	if resp.Owner.Login != "" && resp.ID != "" {
		rawURL = fmt.Sprintf("https://gist.githubusercontent.com/%s/%s/raw/best_ip.txt", resp.Owner.Login, resp.ID)
	}

	return GistResult{
		GistID:      resp.ID,
		RevisionURL: revURL,
		RawURL:      rawURL,
	}, nil
}

// BroadcastTelegram 向私聊发送完整汇总(含Gist)+明细文件；向频道与群组仅发送明细文件(防泄露Gist)
func BroadcastTelegram(
	ctx context.Context,
	cfg config.AppConfig,
	results []probe.DetailResult,
	detailPath string,
	gistRes GistResult,
	gistErr string,
	nowStr string,
) (sentCount int, errs []string) {
	token := strings.TrimSpace(cfg.TGBotToken)
	if token == "" {
		return 0, []string{"未配置 Telegram Bot Token"}
	}

	dmTargets, publicTargets := splitTGTargets(cfg.TGChatID, cfg.TGChannelID, cfg.TGGroupID)
	if len(dmTargets) == 0 && len(publicTargets) == 0 {
		return 0, []string{"未配置任何 Telegram 接收 ID"}
	}

	if len(dmTargets) > 0 {
		msgHTML := buildTGHTMLMessage(results, gistRes, gistErr, nowStr)
		for _, cid := range dmTargets {
			if err := sendTGMessage(ctx, token, cid, msgHTML); err != nil {
				errs = append(errs, fmt.Sprintf("私聊 %s 发送文本失败: %v", cid, err))
				continue
			}
			if len(results) > 0 && detailPath != "" {
				caption := fmt.Sprintf("CF 优选明细 (%d 个) - %s", len(results), nowStr)
				if err := sendTGDocument(ctx, token, cid, detailPath, "best_detail.txt", caption); err != nil {
					errs = append(errs, fmt.Sprintf("私聊 %s 发送文件失败: %v", cid, err))
					continue
				}
			}
			sentCount++
		}
	}

	if len(publicTargets) > 0 && len(results) > 0 && detailPath != "" {
		caption := fmt.Sprintf("CF 优选明细 (%d 个) - %s", len(results), nowStr)
		for _, cid := range publicTargets {
			if err := sendTGDocument(ctx, token, cid, detailPath, "best_detail.txt", caption); err != nil {
				errs = append(errs, fmt.Sprintf("频道/群组 %s 发送文件失败: %v", cid, err))
				continue
			}
			sentCount++
		}
	}

	return sentCount, errs
}

func buildTGHTMLMessage(results []probe.DetailResult, gistRes GistResult, gistErr string, nowStr string) string {
	var lines []string
	lines = append(lines, "<b>⚡ CFdata-Web 本地优选完成</b>")
	lines = append(lines, fmt.Sprintf("🕒 时间: <code>%s</code>", html.EscapeString(nowStr)))
	lines = append(lines, fmt.Sprintf("📊 可用节点: <b>%d</b> 个", len(results)))

	if len(results) > 0 {
		lines = append(lines, "")
		lines = append(lines, "<b>🏆 最优前 10 节点:</b>")
		limit := len(results)
		if limit > 10 {
			limit = 10
		}
		for i := 0; i < limit; i++ {
			r := results[i]
			addr := html.EscapeString(net.JoinHostPort(r.IP, strconv.Itoa(r.Port)))
			if r.AvgSpeed > 0 {
				lines = append(lines, fmt.Sprintf("%d. <code>%s</code> · <b>%.2f MB/s</b> · %.1fms · %s",
					i+1, addr, r.AvgSpeed, r.AvgMS, html.EscapeString(r.DataCenter)))
			} else {
				lines = append(lines, fmt.Sprintf("%d. <code>%s</code> · %.1fms · 丢包%.0f%% · %s",
					i+1, addr, r.AvgMS, r.LossRate, html.EscapeString(r.DataCenter)))
			}
		}
	}
	if gistRes.RevisionURL != "" {
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf(`🔗 Gist: <a href="%s">查看本次记录</a>`, html.EscapeString(gistRes.RevisionURL)))
	}
	if gistRes.RawURL != "" {
		lines = append(lines, fmt.Sprintf("📄 Raw: <code>%s</code>", html.EscapeString(gistRes.RawURL)))
	}
	if gistErr != "" {
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf("⚠️ Gist 上传失败: <code>%s</code>", html.EscapeString(truncateStr(gistErr, 180))))
	}
	return strings.Join(lines, "\n")
}

func splitTGTargets(dmRaw, chanRaw, grpRaw string) (dm []string, pub []string) {
	seen := make(map[string]bool)
	parse := func(raw string) []string {
		var out []string
		raw = strings.ReplaceAll(raw, "\n", ",")
		for _, part := range strings.Split(raw, ",") {
			cid := strings.TrimSpace(part)
			if cid != "" && !seen[cid] {
				seen[cid] = true
				out = append(out, cid)
			}
		}
		return out
	}
	dm = parse(dmRaw)
	pub = append(pub, parse(chanRaw)...)
	pub = append(pub, parse(grpRaw)...)
	return dm, pub
}

func sendTGMessage(ctx context.Context, token, chatID, textHTML string) error {
	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     textHTML,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	status, body, err := doJSONRequest(ctx, http.MethodPost, apiURL, payload, nil, 20*time.Second)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("HTTP %d: %s", status, truncateStr(string(body), 160))
	}
	return nil
}

func sendTGDocument(ctx context.Context, token, chatID, filePath, uploadName, caption string) error {
	fileBytes, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	_ = mw.WriteField("chat_id", chatID)
	if caption != "" {
		_ = mw.WriteField("caption", caption)
	}
	part, err := mw.CreateFormFile("document", uploadName)
	if err != nil {
		return err
	}
	if _, err := part.Write(fileBytes); err != nil {
		return err
	}
	_ = mw.Close()

	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendDocument", token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, &bodyBuf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateStr(string(respBody), 160))
	}
	return nil
}

// UpdateCloudflareDNS 将最快的 Top N 个 IP 同步写入指定 Cloudflare 域名记录 (A 或 AAAA)
func UpdateCloudflareDNS(ctx context.Context, cfg config.AppConfig, results []probe.DetailResult) (int, error) {
	token := strings.TrimSpace(cfg.CFAPIToken)
	zoneID := strings.TrimSpace(cfg.CFZoneID)
	domain := strings.TrimSpace(cfg.CFDomain)
	if token == "" || zoneID == "" || domain == "" {
		return 0, fmt.Errorf("请完整填写 CF API Token、Zone ID 和域名")
	}
	if len(results) == 0 {
		return 0, fmt.Errorf("没有可用 IP 可更新")
	}

	recordType := "A"
	if strings.Contains(results[0].IP, ":") {
		recordType = "AAAA"
	}

	var targetIPs []string
	seen := make(map[string]bool)
	limit := cfg.CFDnsCount
	if limit <= 0 {
		limit = 5
	}
	for _, r := range results {
		isV6 := strings.Contains(r.IP, ":")
		if (recordType == "AAAA") != isV6 {
			continue
		}
		if !seen[r.IP] {
			seen[r.IP] = true
			targetIPs = append(targetIPs, r.IP)
			if len(targetIPs) >= limit {
				break
			}
		}
	}
	if len(targetIPs) == 0 {
		return 0, fmt.Errorf("没有匹配 %s 类型的 IP", recordType)
	}

	headers := map[string]string{
		"Authorization": "Bearer " + token,
	}
	escapedZone := url.PathEscape(zoneID)
	listURL := fmt.Sprintf("https://api.cloudflare.com/client/v4/zones/%s/dns_records?type=%s&name=%s&per_page=100",
		escapedZone, url.QueryEscape(recordType), url.QueryEscape(domain))
	status, body, err := doJSONRequest(ctx, http.MethodGet, listURL, nil, headers, 20*time.Second)
	if err != nil {
		return 0, err
	}
	if status < 200 || status >= 300 {
		return 0, fmt.Errorf("查询 DNS 失败 HTTP %d: %s", status, truncateStr(string(body), 200))
	}

	var listResp struct {
		Success bool `json:"success"`
		Result  []struct {
			ID      string `json:"id"`
			Content string `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil || !listResp.Success {
		return 0, fmt.Errorf("解析 CF DNS 列表失败: %s", truncateStr(string(body), 200))
	}

	baseURL := fmt.Sprintf("https://api.cloudflare.com/client/v4/zones/%s/dns_records", escapedZone)
	existing := listResp.Result

	for i, ip := range targetIPs {
		recPayload := map[string]any{
			"type":    recordType,
			"name":    domain,
			"content": ip,
			"ttl":     60,
			"proxied": cfg.CFProxied,
		}
		if i < len(existing) {
			u := fmt.Sprintf("%s/%s", baseURL, url.PathEscape(existing[i].ID))
			st, rb, err := doJSONRequest(ctx, http.MethodPut, u, recPayload, headers, 15*time.Second)
			if err != nil || st < 200 || st >= 300 || !cfAPISuccess(rb) {
				return i, fmt.Errorf("更新记录 %s 失败: %v %s", ip, err, truncateStr(string(rb), 150))
			}
		} else {
			st, rb, err := doJSONRequest(ctx, http.MethodPost, baseURL, recPayload, headers, 15*time.Second)
			if err != nil || st < 200 || st >= 300 || !cfAPISuccess(rb) {
				return i, fmt.Errorf("创建记录 %s 失败: %v %s", ip, err, truncateStr(string(rb), 150))
			}
		}
	}

	for j := len(targetIPs); j < len(existing); j++ {
		u := fmt.Sprintf("%s/%s", baseURL, url.PathEscape(existing[j].ID))
		_, _, _ = doJSONRequest(ctx, http.MethodDelete, u, nil, headers, 15*time.Second)
	}

	return len(targetIPs), nil
}

func cfAPISuccess(body []byte) bool {
	var res struct {
		Success bool `json:"success"`
	}
	return json.Unmarshal(body, &res) == nil && res.Success
}

func doJSONRequest(ctx context.Context, method, rawURL string, payload any, headers map[string]string, timeout time.Duration) (int, []byte, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "CFdata-Web/2.0")
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	return resp.StatusCode, respBytes, err
}

func truncateStr(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}
