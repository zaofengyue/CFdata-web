package speed

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"cfdata/internal/probe"
)

// Result 表示单节点的下载测速结果
type Result struct {
	AvgMBps   float64
	PeakMBps  float64
	BytesRead int64
	Elapsed   time.Duration
	Err       error
}

// Measure 对指定 IP:Port 发起独占持续下载测速，剔除慢启动前 0.5s 计算稳态平均速度
func Measure(ctx context.Context, ip string, port int, rawSpeedURL string, durationSec int) Result {
	if durationSec <= 0 {
		durationSec = 5
	}
	scheme := "http"
	if probe.IsTLSPort(port) {
		scheme = "https"
	}

	uStr := strings.TrimSpace(rawSpeedURL)
	if !strings.HasPrefix(uStr, "http://") && !strings.HasPrefix(uStr, "https://") {
		uStr = scheme + "://" + uStr
	} else {
		// 根据目标端口自动匹配协议头
		if strings.HasPrefix(uStr, "https://") && !probe.IsTLSPort(port) {
			uStr = "http://" + strings.TrimPrefix(uStr, "https://")
		} else if strings.HasPrefix(uStr, "http://") && probe.IsTLSPort(port) {
			uStr = "https://" + strings.TrimPrefix(uStr, "http://")
		}
	}

	parsed, err := url.Parse(uStr)
	if err != nil || parsed.Hostname() == "" {
		return Result{Err: fmt.Errorf("无效测速地址")}
	}
	hostname := parsed.Hostname()
	targetAddr := net.JoinHostPort(ip, strconv.Itoa(port))

	dialer := &net.Dialer{Timeout: 4 * time.Second}
	transport := &http.Transport{
		DialContext: func(dCtx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(dCtx, network, targetAddr)
		},
		TLSHandshakeTimeout:   4 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{
			ServerName:         hostname,
			InsecureSkipVerify: true,
		},
		DisableCompression: true,
	}
	defer transport.CloseIdleConnections()

	// 先保留足够的总上下文时间用于建连与响应头，拿到响应体后再用 durationSec 精确截止读取
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, uStr, nil)
	if err != nil {
		return Result{Err: err}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	client := &http.Client{Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return Result{Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return Result{Err: fmt.Errorf("HTTP %d", resp.StatusCode)}
	}

	maxRun := time.Duration(durationSec) * time.Second
	stopTimer := time.AfterFunc(maxRun, cancel)
	defer stopTimer.Stop()

	buf := make([]byte, 32*1024)
	start := time.Now()
	warmStart := start
	var totalBytes int64
	var warmBytes int64
	warmed := false

	tickStart := start
	var tickBytes int64
	peakMBps := 0.0

	for {
		now := time.Now()
		if now.Sub(start) >= maxRun || ctx.Err() != nil {
			break
		}

		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			now = time.Now()
			totalBytes += int64(n)
			tickBytes += int64(n)

			// 跳过前 0.5 秒 TCP 慢启动
			if !warmed && now.Sub(start) >= 500*time.Millisecond {
				warmed = true
				warmStart = now
			} else if warmed {
				warmBytes += int64(n)
			}

			if tickDur := now.Sub(tickStart).Seconds(); tickDur >= 0.5 {
				cur := float64(tickBytes) / tickDur / 1024.0 / 1024.0
				if cur > peakMBps {
					peakMBps = cur
				}
				tickStart = now
				tickBytes = 0
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			// 若超时前已拿到足够数据则仍算有效结果
			if totalBytes > 0 {
				break
			}
			return Result{Err: readErr}
		}
	}

	elapsed := time.Since(start)
	if totalBytes == 0 || elapsed <= 0 {
		return Result{Err: fmt.Errorf("未收到响应数据")}
	}

	avgMBps := float64(totalBytes) / elapsed.Seconds() / 1024.0 / 1024.0
	if warmed {
		steadyDur := time.Since(warmStart).Seconds()
		if steadyDur >= 0.8 && warmBytes > 0 {
			avgMBps = float64(warmBytes) / steadyDur / 1024.0 / 1024.0
		}
	}
	if peakMBps < avgMBps {
		peakMBps = avgMBps
	}

	return Result{
		AvgMBps:   math.Round(avgMBps*100) / 100,
		PeakMBps:  math.Round(peakMBps*100) / 100,
		BytesRead: totalBytes,
		Elapsed:   elapsed,
	}
}
