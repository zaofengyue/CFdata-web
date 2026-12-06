package server

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"cfdata/internal/config"
	"cfdata/internal/ippool"
	"cfdata/internal/notify"
	"cfdata/internal/probe"
	"cfdata/internal/speed"
)

type wsClient struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (c *wsClient) send(msgType string, data any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.conn.WriteJSON(map[string]any{
		"type": msgType,
		"data": data,
	})
}

// Server 协调 WebUI、WebSocket 实时状态以及测速流水线
type Server struct {
	webFS    embed.FS
	dataDir  string
	cfgMgr   *config.Manager
	upgrader websocket.Upgrader

	clientsMu sync.RWMutex
	clients   map[*wsClient]bool

	locMu     sync.RWMutex
	locations map[string]ippool.Location

	taskMu      sync.Mutex
	taskRunning bool
	taskKind    string
	taskCancel  context.CancelFunc
	pauseCtrl   *probe.PauseController

	resMu         sync.RWMutex
	scanHits      []probe.ScanHit
	dcSummary     []probe.DataCenterSummary
	detailResults []probe.DetailResult
}

func New(webFS embed.FS, dataDir string, cfgMgr *config.Manager) *Server {
	s := &Server{
		webFS:   webFS,
		dataDir: dataDir,
		cfgMgr:  cfgMgr,
		upgrader: websocket.Upgrader{
			CheckOrigin: checkSameOrigin,
		},
		clients:   make(map[*wsClient]bool),
		pauseCtrl: probe.NewPauseController(),
	}
	s.locations = ippool.LoadLocations(dataDir)
	s.detailResults = notify.LoadLastResults(dataDir)
	return s
}

func (s *Server) saveDetailResults(results []probe.DetailResult) {
	copyList := append([]probe.DetailResult(nil), results...)
	s.resMu.Lock()
	s.detailResults = copyList
	s.resMu.Unlock()
	_ = notify.SaveLastResults(s.dataDir, copyList)
}

func checkSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func requireSafeJSONPost(w http.ResponseWriter, r *http.Request) bool {
	if !checkSameOrigin(r) {
		http.Error(w, "forbidden cross-origin request", http.StatusForbidden)
		return false
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if !strings.Contains(ct, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/files", s.handleFiles)
	mux.HandleFunc("/api/files/refresh", s.handleRefreshFile)
	mux.HandleFunc("/api/export/", s.handleExportDownload)
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	raw, err := fs.ReadFile(s.webFS, "web/index.html")
	if err != nil {
		http.Error(w, "无法读取前端页面", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(s.cfgMgr.Get())
	case http.MethodPost:
		if !requireSafeJSONPost(w, r) {
			return
		}
		var next config.AppConfig
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.cfgMgr.Update(next); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "config": s.cfgMgr.Get()})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodGet:
		name := r.URL.Query().Get("name")
		content, err := ippool.ReadSourceFile(s.dataDir, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": name, "content": content})
	case http.MethodPost:
		if !requireSafeJSONPost(w, r) {
			return
		}
		var body struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := ippool.SaveSourceFile(s.dataDir, body.Name, body.Content); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.broadcastLog(fmt.Sprintf("已保存文件 %s", body.Name))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRefreshFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireSafeJSONPost(w, r) {
		return
	}
	var body struct {
		Name       string `json:"name"`
		FromRemote bool   `json:"fromRemote"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if body.Name == "locations.json" {
		cnt, err := ippool.RefreshLocationsOnline(r.Context(), s.dataDir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		s.locMu.Lock()
		s.locations = ippool.LoadLocations(s.dataDir)
		s.locMu.Unlock()
		s.broadcastLog(fmt.Sprintf("已在线更新 locations.json，共 %d 个全球机房", cnt))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "count": cnt})
		return
	}

	content, err := ippool.RefreshOfficialFile(r.Context(), s.dataDir, body.Name, body.FromRemote)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	action := "恢复默认"
	if body.FromRemote {
		action = "在线更新"
	}
	s.broadcastLog(fmt.Sprintf("已%s %s", action, body.Name))
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "content": content})
}

func (s *Server) handleExportDownload(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimPrefix(r.URL.Path, "/api/export/")
	var allowed string
	switch target {
	case "best_ip.txt", "best_detail.txt", "result.csv":
		allowed = target
	default:
		http.NotFound(w, r)
		return
	}

	s.resMu.RLock()
	details := append([]probe.DetailResult(nil), s.detailResults...)
	s.resMu.RUnlock()

	var data []byte
	if len(details) > 0 {
		bestIP, detailTxt, csvBytes, _ := notify.BuildExportData(details, s.cfgMgr.Get().ExportTopN)
		switch allowed {
		case "best_ip.txt":
			data = []byte(bestIP)
		case "best_detail.txt":
			data = []byte(detailTxt)
		case "result.csv":
			data = csvBytes
		}
	} else {
		fullPath := filepath.Join(s.dataDir, allowed)
		var err error
		data, err = os.ReadFile(fullPath)
		if err != nil {
			http.Error(w, "暂无可导出文件，请先完成优选测试", http.StatusNotFound)
			return
		}
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, allowed))
	if strings.HasSuffix(allowed, ".csv") {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	_, _ = w.Write(data)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	client := &wsClient{conn: conn}
	s.clientsMu.Lock()
	s.clients[client] = true
	s.clientsMu.Unlock()

	defer func() {
		s.clientsMu.Lock()
		delete(s.clients, client)
		s.clientsMu.Unlock()
		_ = conn.Close()
	}()

	// 刚连接时同步当前配置与已有状态
	s.taskMu.Lock()
	running := s.taskRunning
	kind := s.taskKind
	s.taskMu.Unlock()

	s.resMu.RLock()
	hitsCount := len(s.scanHits)
	dcs := append([]probe.DataCenterSummary(nil), s.dcSummary...)
	details := append([]probe.DetailResult(nil), s.detailResults...)
	s.resMu.RUnlock()

	s.locMu.RLock()
	locCount := len(s.locations)
	s.locMu.RUnlock()

	_ = client.send("state_sync", map[string]any{
		"running":       running,
		"taskKind":      kind,
		"paused":        s.pauseCtrl.IsPaused(),
		"hitsCount":     hitsCount,
		"dcSummary":     dcs,
		"detailResults": details,
		"locationCount": locCount,
	})

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var req struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(msg, &req); err != nil {
			continue
		}
		s.dispatchWS(req.Type, req.Data)
	}
}

func (s *Server) broadcast(msgType string, data any) {
	s.clientsMu.RLock()
	list := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		list = append(list, c)
	}
	s.clientsMu.RUnlock()

	for _, c := range list {
		if err := c.send(msgType, data); err != nil {
			_ = c.conn.Close()
		}
	}
}

func (s *Server) broadcastLog(text string) {
	s.broadcast("log", text)
}

func (s *Server) broadcastError(text string) {
	s.broadcast("error", text)
	s.broadcast("log", "[错误] "+text)
}

func (s *Server) tryStartTask(kind string) (context.Context, bool) {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.taskRunning {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.taskRunning = true
	s.taskKind = kind
	s.taskCancel = cancel
	s.pauseCtrl.Reset()
	s.broadcast("task_state", map[string]any{"running": true, "kind": kind, "paused": false})
	return ctx, true
}

func (s *Server) finishTask() {
	s.taskMu.Lock()
	cancel := s.taskCancel
	s.taskRunning = false
	s.taskKind = ""
	s.taskCancel = nil
	s.taskMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.pauseCtrl.Reset()
	s.broadcast("task_state", map[string]any{"running": false, "kind": "", "paused": false})
}

func (s *Server) dispatchWS(msgType string, raw json.RawMessage) {
	switch msgType {
	case "pause_task":
		s.pauseCtrl.Pause()
		s.broadcast("task_state", map[string]any{"running": true, "paused": true})
		s.broadcastLog("已暂停当前扫描...")

	case "resume_task":
		s.pauseCtrl.Resume()
		s.broadcast("task_state", map[string]any{"running": true, "paused": false})
		s.broadcastLog("继续扫描中...")

	case "stop_task":
		s.taskMu.Lock()
		cancel := s.taskCancel
		s.taskMu.Unlock()
		if cancel != nil {
			cancel()
			s.broadcastLog("正在停止当前任务...")
		}
		s.pauseCtrl.Resume()

	case "auto_optimize":
		var p struct {
			PasteText string `json:"pasteText"`
		}
		_ = json.Unmarshal(raw, &p)
		go s.runAutoOptimize(p.PasteText)

	case "start_scan":
		var p struct {
			PasteText string `json:"pasteText"`
		}
		_ = json.Unmarshal(raw, &p)
		go s.runStage1Only(p.PasteText)

	case "start_detail_test":
		var p struct {
			DC string `json:"dc"`
		}
		_ = json.Unmarshal(raw, &p)
		go s.runDetailStage(p.DC)

	case "start_speed_test":
		var p struct {
			IP   string `json:"ip"`
			Port int    `json:"port"`
		}
		_ = json.Unmarshal(raw, &p)
		go s.runSingleSpeed(p.IP, p.Port)

	case "batch_speed_test":
		var p struct {
			TopN int `json:"topN"`
		}
		_ = json.Unmarshal(raw, &p)
		go s.runBatchSpeed(p.TopN, false)

	case "compact_ipv4":
		go s.runCompactIPv4()

	case "push_results":
		var p struct {
			Targets []string `json:"targets"` // gist, tg, dns
		}
		_ = json.Unmarshal(raw, &p)
		go s.runPushActions(p.Targets)
	}
}

func (s *Server) loadTargetsFromConfig(ctx context.Context, cfg config.AppConfig, pasteText string) ([]ippool.Target, error) {
	var content string
	var err error
	isOfficial := false

	switch cfg.SourceMode {
	case "official_v4":
		isOfficial = true
		content, err = ippool.ReadSourceFile(s.dataDir, ippool.FileOfficialV4)
	case "official_v6":
		isOfficial = true
		content, err = ippool.ReadSourceFile(s.dataDir, ippool.FileOfficialV6)
	case "custom_file":
		content, err = ippool.ReadSourceFile(s.dataDir, ippool.FileCustomIP)
	case "sub_url":
		if strings.TrimSpace(cfg.SubURL) == "" {
			return nil, fmt.Errorf("请先填写订阅链接 (如 revscan 的 Gist Raw URL)")
		}
		s.broadcastLog("正在拉取订阅列表: " + cfg.SubURL)
		content, err = ippool.FetchURLText(ctx, cfg.SubURL, 20*time.Second)
	case "paste":
		content = pasteText
	default:
		isOfficial = true
		content, err = ippool.ReadSourceFile(s.dataDir, ippool.FileOfficialV4)
	}
	if err != nil {
		return nil, err
	}
	return ippool.ParseTargets(content, cfg.SampleLimit, isOfficial)
}

func (s *Server) filterHitsByColo(hits []probe.ScanHit, coloFilter string) []probe.ScanHit {
	coloFilter = strings.TrimSpace(coloFilter)
	if coloFilter == "" {
		return hits
	}
	include := make(map[string]bool)
	exclude := make(map[string]bool)
	parts := strings.FieldsFunc(coloFilter, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == ' ' || r == '\t' || r == '\n'
	})
	for _, seg := range parts {
		k := strings.ToUpper(strings.TrimSpace(seg))
		if k == "" {
			continue
		}
		if strings.HasPrefix(k, "!") || strings.HasPrefix(k, "-") {
			code := strings.TrimSpace(k[1:])
			if code != "" {
				exclude[code] = true
			}
			continue
		}
		include[k] = true
	}
	if len(include) == 0 && len(exclude) == 0 {
		return hits
	}
	var out []probe.ScanHit
	for _, h := range hits {
		dc := strings.ToUpper(h.DataCenter)
		if exclude[dc] {
			continue
		}
		if len(include) > 0 && !include[dc] {
			continue
		}
		out = append(out, h)
	}
	return out
}

func formatDCSummaryPreview(dcs []probe.DataCenterSummary, limit int) string {
	if limit <= 0 || limit > len(dcs) {
		limit = len(dcs)
	}
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		parts = append(parts, fmt.Sprintf("%s(%d)", dcs[i].DataCenter, dcs[i].IPCount))
	}
	if len(dcs) > limit {
		parts = append(parts, fmt.Sprintf("等%d个机房", len(dcs)))
	}
	return strings.Join(parts, ", ")
}

func (s *Server) finalizeStage1Hits(ctx context.Context, rawHits []probe.ScanHit, coloFilter string) ([]probe.ScanHit, []probe.DataCenterSummary, bool) {
	hits := s.filterHitsByColo(rawHits, coloFilter)
	if len(rawHits) > 0 && len(hits) == 0 {
		rawDCs := probe.BuildDCSummary(rawHits)
		s.resMu.Lock()
		s.scanHits = rawHits
		s.dcSummary = rawDCs
		s.resMu.Unlock()
		s.broadcast("dc_summary", rawDCs)
		if ctx.Err() == nil {
			s.broadcastError(fmt.Sprintf(
				"初筛命中 %d 个节点，但全部被机房过滤 (%s) 排除；实际命中机房: %s（可清空机房过滤或在“机房汇总”中手动选择）",
				len(rawHits), strings.TrimSpace(coloFilter), formatDCSummaryPreview(rawDCs, 6),
			))
		}
		return nil, rawDCs, false
	}

	dcs := probe.BuildDCSummary(hits)
	s.resMu.Lock()
	s.scanHits = hits
	s.dcSummary = dcs
	s.resMu.Unlock()
	s.broadcast("dc_summary", dcs)

	if len(hits) == 0 {
		if ctx.Err() == nil {
			s.broadcastError("初筛未发现可用节点，请尝试放宽延迟或检查网络")
		}
		return nil, dcs, false
	}
	return hits, dcs, true
}

func (s *Server) runStage1Only(pasteText string) {
	ctx, ok := s.tryStartTask("scan")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待或停止后再试")
		return
	}
	defer s.finishTask()

	cfg := s.cfgMgr.Get()
	targets, err := s.loadTargetsFromConfig(ctx, cfg, pasteText)
	if err != nil {
		s.broadcastError("加载目标失败: " + err.Error())
		return
	}

	s.resMu.Lock()
	s.scanHits = nil
	s.dcSummary = nil
	s.resMu.Unlock()

	s.locMu.RLock()
	locs := s.locations
	s.locMu.RUnlock()

	s.broadcastLog(fmt.Sprintf("Stage 1 开始: 共 %d 个待测目标 | 端口 %d | 并发 %d", len(targets), cfg.Port, cfg.Threads))
	rawHits := probe.Stage1Scan(
		ctx, targets, cfg.Port, cfg.TimeoutMS, cfg.Threads, cfg.TraceHost, locs, s.pauseCtrl,
		func(done, total, found int) {
			s.broadcast("progress", map[string]any{"stage": "初筛扫描", "current": done, "total": total, "found": found})
		},
		func(hit probe.ScanHit) {
			s.broadcast("scan_hit", hit)
		},
	)

	hits, dcs, ok := s.finalizeStage1Hits(ctx, rawHits, cfg.ColoFilter)
	if !ok {
		return
	}
	s.broadcastLog(fmt.Sprintf("初筛完成: 命中 %d 个节点，覆盖 %d 个机房，可选择机房继续详细测试", len(hits), len(dcs)))
}

func (s *Server) runDetailStage(selectedDC string) {
	ctx, ok := s.tryStartTask("detail")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待或停止后再试")
		return
	}
	defer s.finishTask()

	cfg := s.cfgMgr.Get()
	s.resMu.RLock()
	var cands []probe.ScanHit
	for _, h := range s.scanHits {
		if selectedDC == "" || strings.EqualFold(h.DataCenter, selectedDC) {
			cands = append(cands, h)
		}
	}
	s.resMu.RUnlock()

	if len(cands) == 0 {
		s.broadcastError("当前没有可详细测试的节点")
		return
	}

	s.resMu.Lock()
	s.detailResults = nil
	s.resMu.Unlock()

	label := selectedDC
	if label == "" {
		label = "全部机房"
	}
	s.broadcastLog(fmt.Sprintf("Stage 2 开始 [%s]: 测试 %d 个节点 × %d 轮 (TLS=%v)", label, len(cands), cfg.TestRounds, cfg.UseTLS))
	results := probe.DetailedTest(
		ctx, cands, cfg.TestRounds, cfg.TimeoutMS, cfg.MaxLossPct, cfg.UseTLS, cfg.TraceHost, 40, s.pauseCtrl,
		func(done, total int) {
			s.broadcast("progress", map[string]any{"stage": "握手评估", "current": done, "total": total, "found": len(cands)})
		},
		func(res probe.DetailResult) {
			s.broadcast("detail_hit", res)
		},
	)

	s.saveDetailResults(results)

	if cfg.AutoExport && len(results) > 0 {
		_, _ = notify.ExportResults(s.dataDir, results, cfg.ExportTopN)
	}
	s.broadcast("detail_complete", results)
	s.broadcastLog(fmt.Sprintf("详细测试完成: 通过筛选 %d/%d 个节点", len(results), len(cands)))
}

func (s *Server) runSingleSpeed(ip string, port int) {
	ctx, ok := s.tryStartTask("single_speed")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待后再测速")
		return
	}
	defer s.finishTask()

	cfg := s.cfgMgr.Get()
	if port <= 0 {
		port = cfg.Port
	}
	s.broadcastLog(fmt.Sprintf("开始单节点测速: %s:%d (%ds)...", ip, port, cfg.SpeedDuration))
	res := speed.Measure(ctx, ip, port, cfg.SpeedURL, cfg.SpeedDuration)

	speedText := "失败"
	if res.Err != nil {
		speedText = "错误: " + res.Err.Error()
		s.broadcastLog(fmt.Sprintf("测速失败 %s:%d -> %v", ip, port, res.Err))
	} else {
		speedText = fmt.Sprintf("%.2f MB/s (峰 %.2f)", res.AvgMBps, res.PeakMBps)
		s.broadcastLog(fmt.Sprintf("测速完成 %s:%d -> 平均 %.2f MB/s (峰值 %.2f MB/s)", ip, port, res.AvgMBps, res.PeakMBps))
	}

	s.resMu.Lock()
	for i := range s.detailResults {
		if s.detailResults[i].IP == ip && s.detailResults[i].Port == port {
			s.detailResults[i].AvgSpeed = res.AvgMBps
			s.detailResults[i].PeakSpeed = res.PeakMBps
			s.detailResults[i].SpeedText = speedText
		}
	}
	snapshot := append([]probe.DetailResult(nil), s.detailResults...)
	s.resMu.Unlock()
	if len(snapshot) > 0 {
		_ = notify.SaveLastResults(s.dataDir, snapshot)
	}

	s.broadcast("speed_single_result", map[string]any{
		"ip":        ip,
		"port":      port,
		"avgSpeed":  res.AvgMBps,
		"peakSpeed": res.PeakMBps,
		"speedText": speedText,
	})
	if cfg.AutoExport && len(snapshot) > 0 {
		_, _ = notify.ExportResults(s.dataDir, snapshot, cfg.ExportTopN)
	}
}

func (s *Server) runBatchSpeed(topN int, fromAuto bool) {
	var ctx context.Context
	if !fromAuto {
		var ok bool
		ctx, ok = s.tryStartTask("batch_speed")
		if !ok {
			s.broadcastError("已有任务正在运行，请等待后再试")
			return
		}
		defer s.finishTask()
	} else {
		ctx = context.Background()
	}

	s.doBatchSpeed(ctx, topN)
}

func (s *Server) doBatchSpeed(ctx context.Context, topN int) {
	cfg := s.cfgMgr.Get()
	if topN <= 0 {
		topN = cfg.SpeedTopN
	}

	s.resMu.RLock()
	list := append([]probe.DetailResult(nil), s.detailResults...)
	s.resMu.RUnlock()

	if len(list) == 0 {
		s.broadcastError("没有可供测速的节点，请先执行握手测试")
		return
	}
	if topN > len(list) {
		topN = len(list)
	}

	s.broadcastLog(fmt.Sprintf("Stage 3 开始: 对前 %d 个低丢包低延迟节点串行独占测速 (%ds/个)...", topN, cfg.SpeedDuration))
	for i := 0; i < topN; i++ {
		if ctx.Err() != nil {
			break
		}
		if s.pauseCtrl != nil && !s.pauseCtrl.WaitIfPaused(ctx) {
			break
		}
		item := list[i]
		s.broadcast("progress", map[string]any{"stage": "带宽测速", "current": i + 1, "total": topN, "found": i})
		res := speed.Measure(ctx, item.IP, item.Port, cfg.SpeedURL, cfg.SpeedDuration)
		if res.Err != nil {
			list[i].SpeedText = "超时/失败"
			s.broadcastLog(fmt.Sprintf("[%d/%d] %s:%d -> 失败 (%v)", i+1, topN, item.IP, item.Port, res.Err))
		} else {
			list[i].AvgSpeed = res.AvgMBps
			list[i].PeakSpeed = res.PeakMBps
			list[i].SpeedText = fmt.Sprintf("%.2f MB/s (峰 %.2f)", res.AvgMBps, res.PeakMBps)
			s.broadcastLog(fmt.Sprintf("[%d/%d] %s:%d (%s) -> 均速 %.2f MB/s, 延迟 %.1fms",
				i+1, topN, item.IP, item.Port, item.DataCenter, res.AvgMBps, item.AvgMS))
		}
		s.broadcast("speed_single_result", map[string]any{
			"ip":        list[i].IP,
			"port":      list[i].Port,
			"avgSpeed":  list[i].AvgSpeed,
			"peakSpeed": list[i].PeakSpeed,
			"speedText": list[i].SpeedText,
		})
	}

	// 若设了最低速度阈值，仅保留已测且达到阈值的节点
	var finalSorted []probe.DetailResult
	for _, r := range list {
		if cfg.MinSpeedMBps > 0 && r.AvgSpeed < cfg.MinSpeedMBps {
			continue
		}
		finalSorted = append(finalSorted, r)
	}
	if len(finalSorted) == 0 && cfg.MinSpeedMBps > 0 {
		s.broadcastLog(fmt.Sprintf("没有节点达到最低均速阈值 (%.2f MB/s)", cfg.MinSpeedMBps))
	}
	sort.Slice(finalSorted, func(i, j int) bool {
		if finalSorted[i].AvgSpeed != finalSorted[j].AvgSpeed {
			return finalSorted[i].AvgSpeed > finalSorted[j].AvgSpeed
		}
		if finalSorted[i].LossRate != finalSorted[j].LossRate {
			return finalSorted[i].LossRate < finalSorted[j].LossRate
		}
		return finalSorted[i].AvgMS < finalSorted[j].AvgMS
	})

	s.saveDetailResults(finalSorted)

	s.broadcast("detail_complete", finalSorted)
	if cfg.AutoExport && len(finalSorted) > 0 {
		art, err := notify.ExportResults(s.dataDir, finalSorted, cfg.ExportTopN)
		if err == nil {
			s.broadcastLog(fmt.Sprintf("已导出 %s (%d 条)、best_detail.txt 和 result.csv", filepath.Base(art.BestIPPath), art.ExportCount))
		}
	}
}

// runAutoOptimize 一键完成：Stage1 初筛 -> 取前 80 名 -> Stage2 多轮 TLS 评估 -> Stage3 测速前 N 个 -> 自动导出与联动推送
func (s *Server) runAutoOptimize(pasteText string) {
	ctx, ok := s.tryStartTask("auto")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待或停止后再试")
		return
	}
	defer s.finishTask()

	cfg := s.cfgMgr.Get()
	targets, err := s.loadTargetsFromConfig(ctx, cfg, pasteText)
	if err != nil {
		s.broadcastError("加载目标失败: " + err.Error())
		return
	}

	s.resMu.Lock()
	s.scanHits = nil
	s.dcSummary = nil
	s.detailResults = nil
	s.resMu.Unlock()

	s.locMu.RLock()
	locs := s.locations
	s.locMu.RUnlock()

	s.broadcastLog(fmt.Sprintf("🚀 一键全自动优选启动: 共 %d 目标 | 端口 %d | 并发 %d", len(targets), cfg.Port, cfg.Threads))
	rawHits := probe.Stage1Scan(
		ctx, targets, cfg.Port, cfg.TimeoutMS, cfg.Threads, cfg.TraceHost, locs, s.pauseCtrl,
		func(done, total, found int) {
			s.broadcast("progress", map[string]any{"stage": "1/3 初筛", "current": done, "total": total, "found": found})
		},
		func(hit probe.ScanHit) {
			s.broadcast("scan_hit", hit)
		},
	)
	hits, _, ok := s.finalizeStage1Hits(ctx, rawHits, cfg.ColoFilter)
	if !ok || ctx.Err() != nil {
		return
	}

	// 取延迟最低的前 80 名进入 Stage2 深度握手评估
	detailPoolSize := 80
	if cfg.SpeedTopN*4 > detailPoolSize {
		detailPoolSize = cfg.SpeedTopN * 4
	}
	if detailPoolSize > len(hits) {
		detailPoolSize = len(hits)
	}
	stage2Input := hits[:detailPoolSize]
	s.broadcastLog(fmt.Sprintf("Stage 2: 抽取延迟最低前 %d 个节点进行 %d 轮握手测试...", len(stage2Input), cfg.TestRounds))

	details := probe.DetailedTest(
		ctx, stage2Input, cfg.TestRounds, cfg.TimeoutMS, cfg.MaxLossPct, cfg.UseTLS, cfg.TraceHost, 40, s.pauseCtrl,
		func(done, total int) {
			s.broadcast("progress", map[string]any{"stage": "2/3 握手测试", "current": done, "total": total, "found": len(stage2Input)})
		},
		func(res probe.DetailResult) {
			s.broadcast("detail_hit", res)
		},
	)

	s.saveDetailResults(details)
	s.broadcast("detail_complete", details)

	if len(details) == 0 || ctx.Err() != nil {
		if ctx.Err() == nil {
			s.broadcastError("没有节点通过丢包/延迟阈值筛选，可适当调高最大延迟或丢包率")
		}
		return
	}

	// Stage 3: 串行测速前 SpeedTopN
	s.doBatchSpeed(ctx, cfg.SpeedTopN)

	// 自动触发已启用的联动 (Gist / TG / CF DNS)
	if ctx.Err() == nil {
		var autoTargets []string
		if cfg.GistEnabled {
			autoTargets = append(autoTargets, "gist")
		}
		if cfg.TGEnabled {
			autoTargets = append(autoTargets, "tg")
		}
		if cfg.CFDNSEnabled {
			autoTargets = append(autoTargets, "dns")
		}
		if len(autoTargets) > 0 {
			s.executePush(ctx, autoTargets)
		}
	}
	s.broadcastLog("🎉 一键全自动优选全部完成！")
}

func (s *Server) runCompactIPv4() {
	ctx, ok := s.tryStartTask("compact")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待后再试")
		return
	}
	defer s.finishTask()

	cfg := s.cfgMgr.Get()
	content, err := ippool.ReadSourceFile(s.dataDir, ippool.FileOfficialV4)
	if err != nil {
		s.broadcastError("读取 官方IPv4.txt 失败: " + err.Error())
		return
	}
	subnets := ippool.ExpandAllV4Slash24s(content)
	if len(subnets) == 0 {
		s.broadcastError("官方IPv4.txt 中没有可用于精简的 CIDR 网段")
		return
	}

	s.broadcastLog(fmt.Sprintf("开始精简 IPv4 子网: 共 %d 个 /24 子网，按端口 %d 探测...", len(subnets), cfg.Port))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var valid []string
	var done, foundCnt int64
	sem := make(chan struct{}, 150)

	for _, sub := range subnets {
		if ctx.Err() != nil {
			break
		}
		if s.pauseCtrl != nil && !s.pauseCtrl.WaitIfPaused(ctx) {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(cidr string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			base := strings.TrimSuffix(cidr, "/24")
			parts := strings.Split(base, ".")
			if len(parts) == 4 {
				ip := fmt.Sprintf("%s.%s.%s.%d", parts[0], parts[1], parts[2], 1+rand.Intn(254))
				if probe.QuickProbeSubnet(ctx, ip, cfg.Port, 1200*time.Millisecond) {
					mu.Lock()
					valid = append(valid, cidr)
					mu.Unlock()
					atomic.AddInt64(&foundCnt, 1)
				}
			}
			d := int(atomic.AddInt64(&done, 1))
			if d%50 == 0 || d == len(subnets) {
				s.broadcast("progress", map[string]any{"stage": "精简IPv4", "current": d, "total": len(subnets), "found": int(atomic.LoadInt64(&foundCnt))})
			}
		}(sub)
	}
	wg.Wait()

	if len(valid) == 0 {
		s.broadcastError("精简完成但未检测到存活子网，已保留原 官方IPv4.txt 未做修改")
		return
	}
	sort.Strings(valid)
	if err := ippool.SaveSourceFile(s.dataDir, ippool.FileOfficialV4, strings.Join(valid, "\n")); err != nil {
		s.broadcastError("写入精简后的 官方IPv4.txt 失败: " + err.Error())
		return
	}
	s.broadcastLog(fmt.Sprintf("IPv4 子网精简完成！保留 %d/%d 个活跃 /24 子网并已保存至 官方IPv4.txt", len(valid), len(subnets)))
}

func (s *Server) runPushActions(targets []string) {
	ctx, ok := s.tryStartTask("push")
	if !ok {
		s.broadcastError("已有任务正在运行，请等待后再推送")
		return
	}
	defer s.finishTask()
	s.executePush(ctx, targets)
}

func (s *Server) executePush(ctx context.Context, targets []string) {
	cfg := s.cfgMgr.Get()
	s.resMu.RLock()
	results := append([]probe.DetailResult(nil), s.detailResults...)
	s.resMu.RUnlock()

	if len(results) == 0 {
		s.broadcastError("暂无测试结果，无法推送或更新")
		return
	}

	art, err := notify.ExportResults(s.dataDir, results, cfg.ExportTopN)
	if err != nil {
		s.broadcastError("导出结果文件失败: " + err.Error())
		return
	}

	want := make(map[string]bool)
	for _, t := range targets {
		want[t] = true
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	var gistRes notify.GistResult
	var gistErrStr string

	if want["gist"] {
		s.broadcastLog("正在上传结果到 GitHub Gist...")
		gr, err := notify.UploadGist(ctx, cfg.GistToken, cfg.GistID, art.BestIPText, art.DetailText, nowStr)
		if err != nil {
			gistErrStr = err.Error()
			s.broadcastError("Gist 上传失败: " + gistErrStr)
		} else {
			gistRes = gr
			if cfg.GistID == "" && gr.GistID != "" {
				_ = s.cfgMgr.SetGistID(gr.GistID)
				s.broadcast("config_updated", s.cfgMgr.Get())
			}
			s.broadcastLog("Gist 上传成功: " + gr.RevisionURL)
		}
	}

	if want["tg"] {
		s.broadcastLog("正在推送 Telegram 通知...")
		cnt, errs := notify.BroadcastTelegram(ctx, cfg, results, art.DetailPath, gistRes, gistErrStr, nowStr)
		if cnt > 0 {
			s.broadcastLog(fmt.Sprintf("Telegram 推送成功 (%d 个接收目标)", cnt))
		}
		for _, e := range errs {
			s.broadcastError(e)
		}
	}

	if want["dns"] {
		s.broadcastLog("正在更新 Cloudflare DNS 记录...")
		n, err := notify.UpdateCloudflareDNS(ctx, cfg, results)
		if err != nil {
			s.broadcastError("CF DNS 更新失败: " + err.Error())
		} else {
			s.broadcastLog(fmt.Sprintf("CF DNS 更新成功！%s 已指向前 %d 个最优 IP", cfg.CFDomain, n))
		}
	}
}
