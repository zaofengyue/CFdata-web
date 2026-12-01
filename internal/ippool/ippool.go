package ippool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"cfdata/data"
)

const (
	FileOfficialV4 = "官方IPv4.txt"
	FileOfficialV6 = "官方IPv6.txt"
	FileCustomIP   = "自定义IP.txt"
	FileLocations  = "locations.json"

	officialIPv4URL = "https://www.cloudflare.com/ips-v4"
	officialIPv6URL = "https://www.cloudflare.com/ips-v6"
	locationsURL    = "https://speed.cloudflare.com/locations"
)

// Target 表示单个待测目标 (Port 为 0 时沿用全局设置端口)
type Target struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

func (t Target) Format(defaultPort int) string {
	p := t.Port
	if p <= 0 {
		p = defaultPort
	}
	return net.JoinHostPort(t.IP, strconv.Itoa(p))
}

// Location 对应 Cloudflare 机房位置信息
type Location struct {
	Iata   string  `json:"iata"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Cca2   string  `json:"cca2"`
	Region string  `json:"region"`
	City   string  `json:"city"`
}

var allowedSourceFiles = map[string]bool{
	FileOfficialV4: true,
	FileOfficialV6: true,
	FileCustomIP:   true,
}

func IsAllowedSourceFile(name string) bool {
	return allowedSourceFiles[name]
}

// ReadSourceFile 读取本地三大 IP 库文件
func ReadSourceFile(dir, name string) (string, error) {
	if !IsAllowedSourceFile(name) {
		return "", fmt.Errorf("不支持的文件名: %s", name)
	}
	p := filepath.Join(dir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			emb, embErr := data.FS.ReadFile(name)
			if embErr == nil {
				_ = os.WriteFile(p, emb, 0644)
				return string(emb), nil
			}
		}
		return "", err
	}
	return string(raw), nil
}

// SaveSourceFile 保存本地三大 IP 库文件
func SaveSourceFile(dir, name, content string) error {
	if !IsAllowedSourceFile(name) {
		return fmt.Errorf("不支持的文件名: %s", name)
	}
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0644)
}

// LoadLocations 加载机房映射 (本地优先，失败回退内嵌兜底)
func LoadLocations(dir string) map[string]Location {
	p := filepath.Join(dir, FileLocations)
	raw, err := os.ReadFile(p)
	if err != nil {
		raw, _ = data.FS.ReadFile(FileLocations)
	}
	var list []Location
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &list)
	}
	res := make(map[string]Location, len(list))
	for _, loc := range list {
		if loc.Iata != "" {
			res[strings.ToUpper(loc.Iata)] = loc
		}
	}
	return res
}

// RefreshOfficialFile 从 Cloudflare 官方接口更新 IPv4/IPv6 或恢复内嵌默认
func RefreshOfficialFile(ctx context.Context, dir, name string, fromRemote bool) (string, error) {
	if name != FileOfficialV4 && name != FileOfficialV6 {
		return "", fmt.Errorf("仅支持更新官方IPv4.txt 或 官方IPv6.txt")
	}
	var content string
	if fromRemote {
		u := officialIPv4URL
		if name == FileOfficialV6 {
			u = officialIPv6URL
		}
		fetched, err := FetchURLText(ctx, u, 15*time.Second)
		if err != nil {
			return "", err
		}
		content = fetched
	} else {
		emb, err := data.FS.ReadFile(name)
		if err != nil {
			return "", err
		}
		content = string(emb)
	}
	if err := SaveSourceFile(dir, name, content); err != nil {
		return "", err
	}
	return content, nil
}

// RefreshLocationsOnline 从 Cloudflare 更新全球机房字典
func RefreshLocationsOnline(ctx context.Context, dir string) (int, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, locationsURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://speed.cloudflare.com/")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return 0, err
	}
	var list []Location
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		return 0, fmt.Errorf("解析 locations.json 失败")
	}
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return 0, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, FileLocations), raw, 0644); err != nil {
		return 0, err
	}
	return len(list), nil
}

// FetchURLText 带超时的远程文本拉取 (用于官方库更新及 Gist/订阅源拉取)
func FetchURLText(ctx context.Context, rawURL string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CFdata-Web/2.0")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("请求失败: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// ParseTargets 解析并智能抽样生成待测目标列表
// - isOfficial=true: 对大网段按 /24(IPv4) 或随机主机(IPv6) 分层抽样，sampleLimit 为 0 表示每个 /24 均抽 1 个
// - isOfficial=false: 用于自定义列表/订阅，小网段全展开，大网段按 sampleLimit 保护抽样
func ParseTargets(content string, sampleLimit int, isOfficial bool) ([]Target, error) {
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))

	var directTargets []Target
	var v4Subnets [][4]byte // 每个待抽样 /24 的前 3 字节 (第4字节待随机)
	var v6Prefixes []netip.Prefix

	scanner := bufio.NewScanner(strings.NewReader(content))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// 去除行尾注释
		if idx := strings.Index(line, "#"); idx > 0 {
			line = strings.TrimSpace(line[:idx])
		}

		// 1. ip:port 或 [ipv6]:port
		if host, portStr, err := net.SplitHostPort(line); err == nil {
			if p, err := strconv.Atoi(portStr); err == nil && p > 0 && p <= 65535 {
				if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
					directTargets = append(directTargets, Target{IP: addr.Unmap().String(), Port: p})
					continue
				}
			}
		}

		// 2. 纯单个 IP
		if addr, err := netip.ParseAddr(strings.Trim(line, "[]")); err == nil {
			directTargets = append(directTargets, Target{IP: addr.Unmap().String()})
			continue
		}

		// 3. CIDR 网段
		if strings.Contains(line, "/") {
			pfx, err := netip.ParsePrefix(line)
			if err == nil {
				pfx = pfx.Masked()
				if pfx.Addr().Is4() {
					if pfx.Bits() <= 24 {
						v4Subnets = appendV4Slash24s(v4Subnets, pfx, 16384)
					} else {
						directTargets = appendSmallPrefixTargets(directTargets, pfx, 4096)
					}
				} else {
					if pfx.Bits() <= 112 {
						v6Prefixes = append(v6Prefixes, pfx)
					} else {
						directTargets = appendSmallPrefixTargets(directTargets, pfx, 4096)
					}
				}
				continue
			}
		}

		// 4. 起止范围段 (1.1.1.1-1.1.1.50 / 1.1.1.1-50 / 2606:4700::1-2606:4700::20)
		if strings.Contains(line, "-") && !strings.HasPrefix(line, "[") {
			if rangeTargets := expandRangeTargets(line, 65536); len(rangeTargets) > 0 {
				directTargets = append(directTargets, rangeTargets...)
				continue
			}
		}
	}

	var result []Target
	result = append(result, directTargets...)

	// 处理 IPv4 /24 子网抽样
	if len(v4Subnets) > 0 {
		// 打散 /24 子网确保均匀覆盖全部官方大段
		rng.Shuffle(len(v4Subnets), func(i, j int) {
			v4Subnets[i], v4Subnets[j] = v4Subnets[j], v4Subnets[i]
		})
		limit := len(v4Subnets)
		if sampleLimit > 0 && limit > sampleLimit {
			limit = sampleLimit
		} else if !isOfficial && sampleLimit == 0 && limit > 10000 {
			limit = 10000
		}
		for i := 0; i < limit; i++ {
			b := v4Subnets[i]
			// 避开 .0 和 .255
			hostByte := byte(1 + rng.Intn(254))
			ip := netip.AddrFrom4([4]byte{b[0], b[1], b[2], hostByte})
			result = append(result, Target{IP: ip.String()})
		}
	}

	// 处理 IPv6 前缀随机抽样
	if len(v6Prefixes) > 0 {
		totalSamples := sampleLimit
		if totalSamples <= 0 {
			totalSamples = 1400
		}
		prefixes := append([]netip.Prefix(nil), v6Prefixes...)
		if len(prefixes) > 1 {
			rng.Shuffle(len(prefixes), func(i, j int) {
				prefixes[i], prefixes[j] = prefixes[j], prefixes[i]
			})
		}
		if sampleLimit > 0 && len(prefixes) > totalSamples {
			prefixes = prefixes[:totalSamples]
		}
		base := totalSamples / len(prefixes)
		rem := totalSamples % len(prefixes)
		if base < 1 && sampleLimit == 0 {
			base = 1
			rem = 0
		}
		for idx, pfx := range prefixes {
			cnt := base
			if idx < rem {
				cnt++
			}
			for i := 0; i < cnt; i++ {
				ip := randomAddrInPrefix(rng, pfx)
				result = append(result, Target{IP: ip.String()})
			}
		}
	}

	// 去重并打散
	result = dedupTargets(result)
	if len(result) > 1 {
		rng.Shuffle(len(result), func(i, j int) {
			result[i], result[j] = result[j], result[i]
		})
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("未解析出任何有效 IP 目标")
	}
	return result, nil
}

// ExpandAllV4Slash24s 提取 IPv4 库中全部 /24 子网列表 (供精简子网功能使用)
func ExpandAllV4Slash24s(content string) []string {
	seen := make(map[netip.Prefix]bool)
	var list []netip.Prefix
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.Index(line, "#"); idx > 0 {
			line = strings.TrimSpace(line[:idx])
		}
		pfx, err := netip.ParsePrefix(line)
		if err != nil || !pfx.Addr().Is4() {
			continue
		}
		pfx = pfx.Masked()
		if pfx.Bits() > 24 {
			continue
		}
		var buckets [][4]byte
		buckets = appendV4Slash24s(buckets, pfx, 16384)
		for _, b := range buckets {
			sub := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[0], b[1], b[2], 0}), 24)
			if !seen[sub] {
				seen[sub] = true
				list = append(list, sub)
			}
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Addr().Less(list[j].Addr())
	})
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = p.String()
	}
	return out
}

func appendV4Slash24s(dst [][4]byte, pfx netip.Prefix, maxBuckets int) [][4]byte {
	b := pfx.Addr().As4()
	baseVal := uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
	shift := 24 - pfx.Bits()
	if shift < 0 {
		return dst
	}
	count := 1 << shift
	if count > maxBuckets {
		count = maxBuckets
	}
	for i := 0; i < count; i++ {
		val := baseVal + uint32(i)
		dst = append(dst, [4]byte{byte(val >> 16), byte(val >> 8), byte(val), 0})
	}
	return dst
}

func appendSmallPrefixTargets(dst []Target, pfx netip.Prefix, maxHosts int) []Target {
	cur := pfx.Addr()
	count := 0
	for pfx.Contains(cur) {
		dst = append(dst, Target{IP: cur.String()})
		count++
		if count >= maxHosts {
			break
		}
		cur = cur.Next()
		if !cur.IsValid() {
			break
		}
	}
	return dst
}

func randomAddrInPrefix(rng *rand.Rand, pfx netip.Prefix) netip.Addr {
	bits := pfx.Bits()
	raw := pfx.Addr().As16()
	var rnd [16]byte
	for i := 0; i < 16; i += 4 {
		v := rng.Uint32()
		rnd[i] = byte(v >> 24)
		rnd[i+1] = byte(v >> 16)
		rnd[i+2] = byte(v >> 8)
		rnd[i+3] = byte(v)
	}
	for bit := bits; bit < 128; bit++ {
		byteIdx := bit / 8
		bitMask := byte(1 << (7 - (bit % 8)))
		if (rnd[byteIdx] & bitMask) != 0 {
			raw[byteIdx] |= bitMask
		} else {
			raw[byteIdx] &^= bitMask
		}
	}
	return netip.AddrFrom16(raw)
}

func expandRangeTargets(line string, maxHosts int) []Target {
	parts := strings.SplitN(line, "-", 2)
	if len(parts) != 2 {
		return nil
	}
	startStr := strings.TrimSpace(parts[0])
	endStr := strings.TrimSpace(parts[1])
	startAddr, err := netip.ParseAddr(startStr)
	if err != nil {
		return nil
	}
	if startAddr.Is4() && !strings.Contains(endStr, ".") && !strings.Contains(endStr, ":") {
		if idx := strings.LastIndex(startStr, "."); idx != -1 {
			endStr = startStr[:idx+1] + endStr
		}
	}
	endAddr, err := netip.ParseAddr(endStr)
	if err != nil || startAddr.Is4() != endAddr.Is4() || endAddr.Less(startAddr) {
		return nil
	}
	var out []Target
	cur := startAddr
	for {
		out = append(out, Target{IP: cur.String()})
		if cur == endAddr || len(out) >= maxHosts {
			break
		}
		cur = cur.Next()
		if !cur.IsValid() {
			break
		}
	}
	return out
}

func dedupTargets(in []Target) []Target {
	seen := make(map[Target]bool, len(in))
	out := make([]Target, 0, len(in))
	for _, t := range in {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}
