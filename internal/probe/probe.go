package probe

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cfdata/internal/ippool"
)

// PauseController 控制扫描任务的暂停、继续与中断
type PauseController struct {
	mu     sync.Mutex
	cond   *sync.Cond
	paused bool
}

func NewPauseController() *PauseController {
	c := &PauseController{}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *PauseController) Pause() {
	c.mu.Lock()
	c.paused = true
	c.mu.Unlock()
}

func (c *PauseController) Resume() {
	c.mu.Lock()
	c.paused = false
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *PauseController) Reset() {
	c.Resume()
}

func (c *PauseController) IsPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

func (c *PauseController) WaitIfPaused(ctx context.Context) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.paused {
		if ctx.Err() != nil {
			return false
		}
		c.cond.Wait()
	}
	return ctx.Err() == nil
}

// ScanHit 表示 Stage1 初筛命中的有效节点
type ScanHit struct {
	IP         string  `json:"ip"`
	Port       int     `json:"port"`
	DataCenter string  `json:"dataCenter"`
	Region     string  `json:"region"`
	City       string  `json:"city"`
	Country    string  `json:"country"`
	LatencyMS  float64 `json:"latencyMs"`
	LatencyStr string  `json:"latencyStr"`
}

// DataCenterSummary 按机房汇总的统计结果
type DataCenterSummary struct {
	DataCenter string  `json:"dataCenter"`
	Region     string  `json:"region"`
	City       string  `json:"city"`
	Country    string  `json:"country"`
	IPCount    int     `json:"ipCount"`
	MinLatency float64 `json:"minLatency"`
}

// DetailResult 表示 Stage2 多轮握手后的延迟、抖动与丢包明细
type DetailResult struct {
	IP         string  `json:"ip"`
	Port       int     `json:"port"`
	DataCenter string  `json:"dataCenter"`
	Region     string  `json:"region"`
	City       string  `json:"city"`
	Country    string  `json:"country"`
	LossRate   float64 `json:"lossRate"` // 0 ~ 100 (%)
	MinMS      float64 `json:"minMs"`
	AvgMS      float64 `json:"avgMs"`
	MaxMS      float64 `json:"maxMs"`
	JitterMS   float64 `json:"jitterMs"`
	AvgSpeed   float64 `json:"avgSpeed"`  // MB/s (Stage3 测速后填充)
	PeakSpeed  float64 `json:"peakSpeed"` // MB/s
	SpeedText  string  `json:"speedText"`
}

// IsTLSPort 判断端口是否为常见 HTTPS/TLS 端口
func IsTLSPort(port int) bool {
	switch port {
	case 443, 2053, 2083, 2087, 2096, 8443:
		return true
	}
	return false
}

// Stage1Scan 对目标列表按指定端口执行快速探测，提取 CF-RAY / trace 机房代号与延迟
func Stage1Scan(
	ctx context.Context,
	targets []ippool.Target,
	defaultPort int,
	timeoutMS int,
	threads int,
	traceHost string,
	locations map[string]ippool.Location,
	pauseCtrl *PauseController,
	onProgress func(done, total, found int),
	onHit func(hit ScanHit),
) []ScanHit {
	total := len(targets)
	if total == 0 {
		return nil
	}
	if threads <= 0 {
		threads = 100
	}
	if threads > total {
		threads = total
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}

	taskCh := make(chan ippool.Target, threads*2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var hits []ScanHit
	var doneCnt, foundCnt int64

	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskCh {
				if ctx.Err() != nil {
					continue
				}
				if pauseCtrl != nil && !pauseCtrl.WaitIfPaused(ctx) {
					continue
				}

				port := t.Port
				if port <= 0 {
					port = defaultPort
				}
				hit, ok := probeTrace(ctx, t.IP, port, timeout, traceHost, locations)
				if ok {
					mu.Lock()
					hits = append(hits, hit)
					mu.Unlock()
					atomic.AddInt64(&foundCnt, 1)
					if onHit != nil {
						onHit(hit)
					}
				}
				d := int(atomic.AddInt64(&doneCnt, 1))
				if onProgress != nil && (d%10 == 0 || d == total) {
					onProgress(d, total, int(atomic.LoadInt64(&foundCnt)))
				}
			}
		}()
	}

dispatchLoop:
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		if pauseCtrl != nil && !pauseCtrl.WaitIfPaused(ctx) {
			break
		}
		select {
		case taskCh <- t:
		case <-ctx.Done():
			break dispatchLoop
		}
	}
	close(taskCh)
	wg.Wait()

	sort.Slice(hits, func(i, j int) bool {
		return hits[i].LatencyMS < hits[j].LatencyMS
	})
	return hits
}

func probeTrace(
	ctx context.Context,
	ip string,
	port int,
	timeout time.Duration,
	traceHost string,
	locations map[string]ippool.Location,
) (ScanHit, bool) {
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}
	isTLS := IsTLSPort(port)

	dialCtx, dialCancel := context.WithTimeout(ctx, timeout)
	defer dialCancel()

	var conn net.Conn
	var err error
	start := time.Now()

	if isTLS {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config: &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         traceHost,
				NextProtos:         []string{"http/1.1"},
			},
		}
		conn, err = tlsDialer.DialContext(dialCtx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(dialCtx, "tcp", addr)
	}
	if err != nil {
		return ScanHit{}, false
	}
	defer conn.Close()

	// 对 TLS 端口，tcp+tls 握手耗时即真实建连体验；对纯 TCP 端口亦同理
	connectDur := time.Since(start)
	_ = conn.SetDeadline(time.Now().Add(timeout + 600*time.Millisecond))

	reqStr := fmt.Sprintf(
		"GET /cdn-cgi/trace HTTP/1.1\r\nHost: %s\r\nUser-Agent: Mozilla/5.0\r\nAccept: */*\r\nConnection: close\r\n\r\n",
		traceHost,
	)
	if _, err := conn.Write([]byte(reqStr)); err != nil {
		return ScanHit{}, false
	}

	reader := bufio.NewReaderSize(conn, 2048)
	httpResp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		return ScanHit{}, false
	}
	defer httpResp.Body.Close()

	// 拒绝 4xx/5xx（例如 Cloudflare error code: 1034 / 1003 等 403 受限边缘 IP 也会带 CF-RAY）
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 400 {
		return ScanHit{}, false
	}

	bodyBytes, _ := io.ReadAll(io.LimitReader(httpResp.Body, 2048))
	cfRay := strings.TrimSpace(httpResp.Header.Get("CF-RAY"))
	serverHdr := strings.ToLower(httpResp.Header.Get("Server"))

	dc := ""
	if cfRay != "" {
		parts := strings.Split(cfRay, "-")
		if len(parts) >= 2 {
			dc = strings.ToUpper(strings.TrimSpace(parts[len(parts)-1]))
		}
	}
	bodyStr := string(bodyBytes)
	if dc == "" && strings.Contains(bodyStr, "colo=") {
		for _, line := range strings.Split(bodyStr, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "colo=") {
				dc = strings.ToUpper(strings.TrimPrefix(line, "colo="))
				break
			}
		}
	}

	// 若用户测的是自定义反代节点 (非 CF 原生响应头)，2xx/3xx 响应亦可识别为 PROXY
	if dc == "" {
		if strings.Contains(serverHdr, "cloudflare") {
			dc = "CF"
		} else {
			dc = "PROXY"
		}
	}

	loc := locations[dc]
	latMS := math.Round(float64(connectDur.Microseconds())/100.0) / 10.0 // 保留 0.1ms
	return ScanHit{
		IP:         ip,
		Port:       port,
		DataCenter: dc,
		Region:     loc.Region,
		City:       loc.City,
		Country:    loc.Cca2,
		LatencyMS:  latMS,
		LatencyStr: fmt.Sprintf("%.1f ms", latMS),
	}, true
}

// BuildDCSummary 将 Stage1 结果按机房聚合并按最低延迟升序排列
func BuildDCSummary(hits []ScanHit) []DataCenterSummary {
	m := make(map[string]*DataCenterSummary)
	for _, h := range hits {
		item, ok := m[h.DataCenter]
		if !ok {
			item = &DataCenterSummary{
				DataCenter: h.DataCenter,
				Region:     h.Region,
				City:       h.City,
				Country:    h.Country,
				MinLatency: h.LatencyMS,
			}
			m[h.DataCenter] = item
		}
		item.IPCount++
		if h.LatencyMS < item.MinLatency {
			item.MinLatency = h.LatencyMS
		}
	}
	out := make([]DataCenterSummary, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MinLatency != out[j].MinLatency {
			return out[i].MinLatency < out[j].MinLatency
		}
		return out[i].IPCount > out[j].IPCount
	})
	return out
}

// DetailedTest 对筛选出的节点执行多轮握手测试，统计丢包率、平均延迟与抖动
func DetailedTest(
	ctx context.Context,
	candidates []ScanHit,
	rounds int,
	timeoutMS int,
	maxLossPct float64,
	useTLS bool,
	traceHost string,
	threads int,
	pauseCtrl *PauseController,
	onProgress func(done, total int),
	onResult func(res DetailResult),
) []DetailResult {
	total := len(candidates)
	if total == 0 {
		return nil
	}
	if rounds <= 0 {
		rounds = 6
	}
	if threads <= 0 {
		threads = 40
	}
	if threads > total {
		threads = total
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 1000 * time.Millisecond
	}

	taskCh := make(chan ScanHit, threads*2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var results []DetailResult
	var doneCnt int64

	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range taskCh {
				if ctx.Err() != nil {
					continue
				}
				if pauseCtrl != nil && !pauseCtrl.WaitIfPaused(ctx) {
					continue
				}
				res, ok := testSingleNode(ctx, item, rounds, timeout, maxLossPct, useTLS, traceHost)
				if ok {
					mu.Lock()
					results = append(results, res)
					mu.Unlock()
					if onResult != nil {
						onResult(res)
					}
				}
				d := int(atomic.AddInt64(&doneCnt, 1))
				if onProgress != nil && (d%5 == 0 || d == total) {
					onProgress(d, total)
				}
			}
		}()
	}

dispatchLoop:
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		if pauseCtrl != nil && !pauseCtrl.WaitIfPaused(ctx) {
			break
		}
		select {
		case taskCh <- c:
		case <-ctx.Done():
			break dispatchLoop
		}
	}
	close(taskCh)
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].LossRate != results[j].LossRate {
			return results[i].LossRate < results[j].LossRate
		}
		if results[i].AvgMS != results[j].AvgMS {
			return results[i].AvgMS < results[j].AvgMS
		}
		return results[i].JitterMS < results[j].JitterMS
	})
	return results
}

func testSingleNode(
	ctx context.Context,
	item ScanHit,
	rounds int,
	timeout time.Duration,
	maxLossPct float64,
	useTLS bool,
	traceHost string,
) (DetailResult, bool) {
	addr := net.JoinHostPort(item.IP, strconv.Itoa(item.Port))
	dialer := &net.Dialer{Timeout: timeout}
	doTLS := useTLS && IsTLSPort(item.Port)

	rtts := make([]float64, 0, rounds)
	for r := 0; r < rounds; r++ {
		if ctx.Err() != nil {
			break
		}
		t0 := time.Now()
		dialCtx, dialCancel := context.WithTimeout(ctx, timeout)
		var conn net.Conn
		var err error
		if doTLS {
			tlsDialer := &tls.Dialer{
				NetDialer: dialer,
				Config: &tls.Config{
					InsecureSkipVerify: true,
					ServerName:         traceHost,
				},
			}
			conn, err = tlsDialer.DialContext(dialCtx, "tcp", addr)
		} else {
			conn, err = dialer.DialContext(dialCtx, "tcp", addr)
		}
		dialCancel()
		if err != nil {
			continue
		}
		elapsed := float64(time.Since(t0).Microseconds()) / 1000.0
		conn.Close()
		if elapsed > float64(timeout.Milliseconds()) {
			continue
		}
		rtts = append(rtts, elapsed)
	}

	if len(rtts) == 0 {
		return DetailResult{}, false
	}

	lossRate := float64(rounds-len(rtts)) * 100.0 / float64(rounds)
	if lossRate > maxLossPct {
		return DetailResult{}, false
	}

	minV, maxV, sumV := rtts[0], rtts[0], 0.0
	for _, v := range rtts {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
		sumV += v
	}
	avgV := sumV / float64(len(rtts))

	// 计算平均绝对抖动 (Jitter)
	jitterSum := 0.0
	for _, v := range rtts {
		jitterSum += math.Abs(v - avgV)
	}
	jitter := jitterSum / float64(len(rtts))

	return DetailResult{
		IP:         item.IP,
		Port:       item.Port,
		DataCenter: item.DataCenter,
		Region:     item.Region,
		City:       item.City,
		Country:    item.Country,
		LossRate:   math.Round(lossRate*10) / 10,
		MinMS:      math.Round(minV*10) / 10,
		AvgMS:      math.Round(avgV*10) / 10,
		MaxMS:      math.Round(maxV*10) / 10,
		JitterMS:   math.Round(jitter*10) / 10,
		SpeedText:  "未测速",
	}, true
}

// QuickProbeSubnet 检查单个 /24 子网随机 IP 是否通畅 (供精简 IPv4 子网使用)
func QuickProbeSubnet(ctx context.Context, ip string, port int, timeout time.Duration) bool {
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}
	if IsTLSPort(port) {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config: &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         "cloudflare.com",
			},
		}
		c, err := tlsDialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false
		}
		c.Close()
		return true
	}
	c, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
