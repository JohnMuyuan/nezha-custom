package controller

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

const (
	agentUpgradeRepo            = "JohnMuyuan/nezha-custom"
	agentUpgradeTagPrefix       = "agent-v"
	agentUpgradeReleaseCacheTTL = 60 * time.Second
	agentUpgradeTokenTTL        = 5 * time.Minute
	agentUpgradeJobTTL          = 30 * time.Minute
	agentUpgradeMaxJobs         = 16
	agentUpgradeMaxTokens       = 256
	agentUpgradeMaxConcurrency  = 4
	agentUpgradeMaxBinaryBytes  = 64 << 20
	agentUpgradeCmdTimeout      = 3 * time.Minute
	agentUpgradeVerifyTimeout   = 70 * time.Second // outlasts the health check and rollback of the upgrade script
)

var (
	agentUpgradeTagRE     = regexp.MustCompile(`^agent-v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	agentUpgradeSHA256RE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	agentUpgradeSafeURLRE = regexp.MustCompile(`^[A-Za-z0-9._~:/?#\[\]@!$&()*+,;=%-]+$`)
	agentUpgradeCacheDir  = filepath.Join(os.TempDir(), "nezha-agent-upgrade-cache")
	agentUpgradeHTTP      = &http.Client{Timeout: 30 * time.Second}
	agentUpgradeDLHTTP    = &http.Client{Timeout: 3 * time.Minute}
	agentUpgradeDLGroup   singleflight.Group
)

type AgentUpgradeAsset struct {
	Arch        string `json:"arch"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"download_url"`
	SHA256      string `json:"sha256"`
}

type AgentUpgradeRelease struct {
	Tag         string                       `json:"tag"`
	Version     string                       `json:"version"`
	PublishedAt string                       `json:"published_at"`
	HTMLURL     string                       `json:"html_url"`
	Assets      map[string]AgentUpgradeAsset `json:"assets"`
}

type AgentUpgradeRunRequest struct {
	ServerIDs     []uint64 `json:"server_ids"`
	Tag           string   `json:"tag,omitempty"`
	UsePanelProxy bool     `json:"use_panel_proxy"`
	MirrorPrefix  string   `json:"mirror_prefix,omitempty"`
	Force         bool     `json:"force,omitempty"`
}

type AgentUpgradeServerResult struct {
	ServerID   uint64 `json:"server_id"`
	Name       string `json:"name"`
	Platform   string `json:"platform,omitempty"`
	Arch       string `json:"arch,omitempty"`
	OldVersion string `json:"old_version,omitempty"`
	NewVersion string `json:"new_version,omitempty"`
	Status     string `json:"status"` // pending | running | verifying | updated | skipped | offline | dispatched | failed
	Message    string `json:"message,omitempty"`
}

type AgentUpgradeJob struct {
	ID            string                     `json:"id"`
	Tag           string                     `json:"tag"`
	TargetVersion string                     `json:"target_version"`
	UsePanelProxy bool                       `json:"use_panel_proxy"`
	Done          bool                       `json:"done"`
	Error         string                     `json:"error,omitempty"`
	StartedAt     time.Time                  `json:"started_at"`
	FinishedAt    *time.Time                 `json:"finished_at,omitempty"`
	Results       []AgentUpgradeServerResult `json:"results"`
}

type cachedAgentRelease struct {
	release   AgentUpgradeRelease
	expiresAt time.Time
}

type agentUpgradeTokenEntry struct {
	filePath  string
	fileName  string
	expiresAt time.Time
}

var (
	agentUpgradeRelMu    sync.Mutex
	agentUpgradeRelCache = make(map[string]cachedAgentRelease)

	agentUpgradeTokMu  sync.Mutex
	agentUpgradeTokens = make(map[string]agentUpgradeTokenEntry)

	agentUpgradeJobMu sync.Mutex
	agentUpgradeJobs  = make(map[string]*AgentUpgradeJob)
)

func normalizeMirrorPrefix(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("镜像加速前缀必须是有效的 http:// 或 https:// 地址")
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	if !agentUpgradeSafeURLRE.MatchString(s) {
		return "", errors.New("镜像加速前缀包含非法字符")
	}
	return s, nil
}

func applyMirrorPrefix(rawURL, mirrorPrefix string) string {
	if mirrorPrefix == "" {
		return rawURL
	}
	return mirrorPrefix + rawURL
}

func normalizeAgentArch(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "x86_64", "amd64":
		return "amd64", true
	case "aarch64", "arm64":
		return "arm64", true
	default:
		return "", false
	}
}

func parseSHA256Sums(body io.Reader) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(io.LimitReader(body, 64<<10))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if agentUpgradeSHA256RE.MatchString(sum) && name != "" {
			out[name] = sum
		}
	}
	return out
}

type ghReleaseDTO struct {
	TagName     string `json:"tag_name"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Digest             string `json:"digest"`
	} `json:"assets"`
}

var agentUpgradeAssetArch = map[string]string{
	"nezha-agent_linux_amd64": "amd64",
	"nezha-agent_linux_arm64": "arm64",
}

// releaseChecksums returns the SHA-256 of each agent binary as GitHub states it:
// the asset digest of the release API, or SHA256SUMS.txt fetched from GitHub
// directly for releases that predate digests.
func releaseChecksums(ctx context.Context, release *ghReleaseDTO) (map[string]string, error) {
	sums := make(map[string]string)
	sumsURL, missing := "", false
	for _, a := range release.Assets {
		if a.Name == "SHA256SUMS.txt" {
			sumsURL = a.BrowserDownloadURL
		}
		if _, wanted := agentUpgradeAssetArch[a.Name]; !wanted {
			continue
		}
		if digest, ok := strings.CutPrefix(strings.ToLower(a.Digest), "sha256:"); ok && agentUpgradeSHA256RE.MatchString(digest) {
			sums[a.Name] = digest
		} else {
			missing = true
		}
	}
	if !missing {
		return sums, nil
	}
	if sumsURL == "" {
		return nil, fmt.Errorf("Release %s 缺少 SHA256SUMS.txt 校验文件", release.TagName)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nezha-custom-dashboard")
	resp, err := agentUpgradeHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("从 GitHub 直连下载 SHA256SUMS.txt 失败（校验值不走镜像）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载 SHA256SUMS.txt 返回 HTTP %d", resp.StatusCode)
	}
	for name, sum := range parseSHA256Sums(resp.Body) {
		if sums[name] == "" {
			sums[name] = sum
		}
	}
	return sums, nil
}

func fetchAgentUpgradeRelease(ctx context.Context, tag, mirrorPrefix string, bypassCache bool) (AgentUpgradeRelease, error) {
	tag = strings.TrimSpace(tag)
	if tag != "" && !agentUpgradeTagRE.MatchString(tag) {
		return AgentUpgradeRelease{}, fmt.Errorf("无效的 Release Tag：%s（格式应为 agent-vX.Y.Z-custom.N）", tag)
	}
	cacheKey := tag + "|" + mirrorPrefix
	now := time.Now()
	if !bypassCache {
		agentUpgradeRelMu.Lock()
		if c, ok := agentUpgradeRelCache[cacheKey]; ok && now.Before(c.expiresAt) {
			agentUpgradeRelMu.Unlock()
			return c.release, nil
		}
		agentUpgradeRelMu.Unlock()
	}

	var chosen *ghReleaseDTO
	if tag == "" {
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=20", agentUpgradeRepo)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			return AgentUpgradeRelease{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "nezha-custom-dashboard")
		resp, err := agentUpgradeHTTP.Do(req)
		if err != nil {
			return AgentUpgradeRelease{}, fmt.Errorf("拉取 GitHub Release 列表失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return AgentUpgradeRelease{}, fmt.Errorf("GitHub API 返回 HTTP %d", resp.StatusCode)
		}
		var list []ghReleaseDTO
		if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&list); err != nil {
			return AgentUpgradeRelease{}, fmt.Errorf("解析 GitHub Release 失败: %w", err)
		}
		for i := range list {
			r := &list[i]
			if r.Draft || r.Prerelease || !agentUpgradeTagRE.MatchString(r.TagName) {
				continue
			}
			chosen = r
			break
		}
		if chosen == nil {
			return AgentUpgradeRelease{}, errors.New("未在仓库中找到可用的 agent-v* Release")
		}
	} else {
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", agentUpgradeRepo, url.PathEscape(tag))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			return AgentUpgradeRelease{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "nezha-custom-dashboard")
		resp, err := agentUpgradeHTTP.Do(req)
		if err != nil {
			return AgentUpgradeRelease{}, fmt.Errorf("拉取 Release %s 失败: %w", tag, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return AgentUpgradeRelease{}, fmt.Errorf("Release %s 不存在或不可访问 (HTTP %d)", tag, resp.StatusCode)
		}
		var single ghReleaseDTO
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&single); err != nil {
			return AgentUpgradeRelease{}, fmt.Errorf("解析 Release %s 失败: %w", tag, err)
		}
		chosen = &single
	}

	// The mirror prefix is a third party. It may carry the bytes, but the value
	// they are checked against always comes from GitHub itself; otherwise the
	// mirror could serve a backdoored binary together with a matching checksum.
	sums, err := releaseChecksums(ctx, chosen)
	if err != nil {
		return AgentUpgradeRelease{}, err
	}
	assets := make(map[string]AgentUpgradeAsset)
	for _, a := range chosen.Assets {
		arch, ok := agentUpgradeAssetArch[a.Name]
		if !ok || sums[a.Name] == "" {
			continue
		}
		assets[arch] = AgentUpgradeAsset{
			Arch:        arch,
			Name:        a.Name,
			Size:        a.Size,
			DownloadURL: a.BrowserDownloadURL,
			SHA256:      sums[a.Name],
		}
	}
	if len(assets) == 0 {
		return AgentUpgradeRelease{}, fmt.Errorf("Release %s 未包含带校验值的 linux amd64/arm64 二进制资产", chosen.TagName)
	}

	rel := AgentUpgradeRelease{
		Tag:         chosen.TagName,
		Version:     strings.TrimPrefix(chosen.TagName, agentUpgradeTagPrefix),
		PublishedAt: chosen.PublishedAt,
		HTMLURL:     chosen.HTMLURL,
		Assets:      assets,
	}
	agentUpgradeRelMu.Lock()
	if len(agentUpgradeRelCache) > 8 {
		clear(agentUpgradeRelCache)
	}
	agentUpgradeRelCache[cacheKey] = cachedAgentRelease{release: rel, expiresAt: time.Now().Add(agentUpgradeReleaseCacheTTL)}
	agentUpgradeRelMu.Unlock()
	return rel, nil
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func ensureCachedUpgradeAsset(ctx context.Context, tag string, asset AgentUpgradeAsset, mirrorPrefix string) (string, error) {
	if !agentUpgradeTagRE.MatchString(tag) || !agentUpgradeSHA256RE.MatchString(asset.SHA256) {
		return "", errors.New("非法的资产校验参数")
	}
	v, err, _ := agentUpgradeDLGroup.Do(asset.SHA256, func() (any, error) {
		if err := os.MkdirAll(agentUpgradeCacheDir, 0o700); err != nil {
			return "", err
		}
		targetPath := filepath.Join(agentUpgradeCacheDir, fmt.Sprintf("%s-%s", tag, filepath.Base(asset.Name)))
		if got, err := fileSHA256Hex(targetPath); err == nil && got == asset.SHA256 {
			return targetPath, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, applyMirrorPrefix(asset.DownloadURL, mirrorPrefix), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "nezha-custom-dashboard")
		resp, err := agentUpgradeDLHTTP.Do(req)
		if err != nil {
			return "", fmt.Errorf("面板中转下载 %s 失败: %w", asset.Name, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("面板中转下载 %s 返回 HTTP %d", asset.Name, resp.StatusCode)
		}
		tmpFile, err := os.CreateTemp(agentUpgradeCacheDir, "dl-*.tmp")
		if err != nil {
			return "", err
		}
		tmpPath := tmpFile.Name()
		defer func() {
			if tmpPath != "" {
				_ = os.Remove(tmpPath)
			}
		}()
		h := sha256.New()
		written, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(resp.Body, agentUpgradeMaxBinaryBytes+1))
		closeErr := tmpFile.Close()
		if err != nil {
			return "", fmt.Errorf("写入中转缓存失败: %w", err)
		}
		if closeErr != nil {
			return "", closeErr
		}
		if written > agentUpgradeMaxBinaryBytes {
			return "", errors.New("下载的二进制超出大小限制 (64 MiB)")
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != asset.SHA256 {
			return "", fmt.Errorf("中转缓存 SHA256 校验失败: got=%s want=%s", got, asset.SHA256)
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			return "", err
		}
		tmpPath = ""
		// Prune stale cached binaries from older releases.
		if entries, err := os.ReadDir(agentUpgradeCacheDir); err == nil {
			cutoff := time.Now().Add(-30 * time.Minute)
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), tag+"-") {
					continue
				}
				if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
					_ = os.Remove(filepath.Join(agentUpgradeCacheDir, e.Name()))
				}
			}
		}
		return targetPath, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

func randomHexToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func issueAgentUpgradeToken(filePath, fileName string) (string, error) {
	tok, err := randomHexToken(32)
	if err != nil {
		return "", err
	}
	now := time.Now()
	agentUpgradeTokMu.Lock()
	defer agentUpgradeTokMu.Unlock()
	for k, v := range agentUpgradeTokens {
		if now.After(v.expiresAt) {
			delete(agentUpgradeTokens, k)
		}
	}
	if len(agentUpgradeTokens) >= agentUpgradeMaxTokens {
		return "", errors.New("中转下载令牌已达上限，请稍后重试")
	}
	agentUpgradeTokens[tok] = agentUpgradeTokenEntry{
		filePath:  filePath,
		fileName:  fileName,
		expiresAt: now.Add(agentUpgradeTokenTTL),
	}
	return tok, nil
}

func panelUpgradeBaseURL(c *gin.Context) string {
	if singleton.Conf != nil {
		if ih := strings.TrimSpace(singleton.Conf.InstallHost); ih != "" {
			if strings.HasPrefix(ih, "http://") || strings.HasPrefix(ih, "https://") {
				return strings.TrimRight(ih, "/")
			}
			if strings.HasSuffix(ih, ":443") {
				return "https://" + ih
			}
			return "http://" + ih
		}
	}
	scheme := "http"
	if requestIsHTTPS(c) {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimSpace(c.Request.Host)
}

func serveAgentUpgradeBinary(c *gin.Context) {
	tok := strings.TrimSpace(c.Param("token"))
	if len(tok) != 64 {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	agentUpgradeTokMu.Lock()
	entry, ok := agentUpgradeTokens[tok]
	expired := ok && time.Now().After(entry.expiresAt)
	if expired {
		delete(agentUpgradeTokens, tok)
	}
	agentUpgradeTokMu.Unlock()
	if !ok || expired {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(entry.fileName)))
	http.ServeFile(c.Writer, c.Request, entry.filePath)
}

// buildAgentUpgradeScript generates a POSIX sh upgrade script compatible with
// systemd (Debian/Ubuntu/EL) and OpenRC (Alpine). It validates SHA256 before
// atomically swapping the binary, uses systemctl --no-block so the detached
// helper does not roll back when its cgroup receives SIGTERM, and rolls back to
// .bak if invoking the restart command itself fails.
func buildAgentUpgradeScript(downloadURL, expectedSHA256 string) (string, error) {
	if !agentUpgradeSHA256RE.MatchString(expectedSHA256) {
		return "", errors.New("非法的 SHA256 校验值")
	}
	u, err := url.Parse(downloadURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || !agentUpgradeSafeURLRE.MatchString(downloadURL) {
		return "", errors.New("非法的下载地址")
	}
	return fmt.Sprintf(`set -eu
URL='%s'
SHA='%s'
# A relay service runs from the same binary: pick the agent process itself.
OLD_PID=""
for p in $(pidof nezha-agent 2>/dev/null || true); do
  if tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null | grep -q ' relay '; then continue; fi
  OLD_PID="$p"
  break
done
BIN=""
if [ -n "$OLD_PID" ] && [ -r "/proc/$OLD_PID/exe" ]; then
  BIN="$(readlink -f "/proc/$OLD_PID/exe" 2>/dev/null || true)"
fi
case "$BIN" in
  *" (deleted)") BIN="${BIN%% (deleted)}" ;;
esac
if [ -z "$BIN" ] || [ ! -f "$BIN" ]; then
  BIN="/opt/nezha/agent/nezha-agent"
fi
DIR="$(dirname "$BIN")"
[ -d "$DIR" ] || { echo "ERR:missing dir $DIR"; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { echo "ERR:sha256sum not found"; exit 1; }
TMP=""
READY=""
SWAPPED="no"
trap 'rm -f "$TMP" "$READY"' EXIT
if [ -f "$BIN" ] && [ "$(sha256sum "$BIN" 2>/dev/null | awk '{print $1}')" = "$SHA" ]; then
  chmod 0755 "$BIN"
  NEW_VER="$("$BIN" -v 2>&1 | head -n 1 || true)"
  [ -n "$NEW_VER" ] || { echo "ERR:staged binary failed -v check"; exit 1; }
else
  TMP="$DIR/.nezha-agent.upgrade.$$"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 15 --max-time 180 "$URL" -o "$TMP"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -T 180 -O "$TMP" "$URL"
  else
    echo "ERR:neither curl nor wget found"; exit 1
  fi
  GOT="$(sha256sum "$TMP" | awk '{print $1}')"
  if [ "$GOT" != "$SHA" ]; then
    echo "ERR:sha256 mismatch got=$GOT want=$SHA"; exit 1
  fi
  chmod 0755 "$TMP"
  NEW_VER="$("$TMP" -v 2>&1 | head -n 1 || true)"
  [ -n "$NEW_VER" ] || { echo "ERR:new binary failed -v check"; exit 1; }
  if [ -f "$BIN" ]; then
    cp -af "$BIN" "$BIN.bak" 2>/dev/null || cp -f "$BIN" "$BIN.bak"
  fi
  mv -f "$TMP" "$BIN"
  TMP=""
  SWAPPED="yes"
fi
RESTART_SH='
trap "" HUP
trap "exit 0" TERM
touch "$1"
BIN="$2"
OLD_PID="$3"
SWAPPED="$4"
sleep 1
do_restart() {
  if command -v systemctl >/dev/null 2>&1 && systemctl list-unit-files nezha-agent.service 2>/dev/null | grep -q nezha-agent.service; then
    systemctl --no-block restart nezha-agent && return 0
  fi
  if command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
    rc-service nezha-agent restart && return 0
  fi
  if command -v service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
    service nezha-agent restart && return 0
  fi
  if [ -n "$OLD_PID" ]; then
    kill -TERM "$OLD_PID" 2>/dev/null || true
    return 0
  fi
  return 1
}
# The restart command succeeds even if the new binary dies at once. Require one
# agent process to stay up; a crash loop never keeps the same pid that long.
stays_up() {
  # Without the old process to compare with there is nothing to judge by.
  [ -n "$OLD_PID" ] && command -v pidof >/dev/null 2>&1 || return 0
  last=""
  same=0
  i=0
  while [ "$i" -lt 45 ]; do
    cur=""
    for p in $(pidof nezha-agent 2>/dev/null); do
      [ "$p" = "$OLD_PID" ] && continue
      if tr "\0" " " < "/proc/$p/cmdline" 2>/dev/null | grep -q " relay "; then continue; fi
      cur="$p"
      break
    done
    if [ -n "$cur" ] && [ "$cur" = "$last" ]; then same=$((same + 1)); else same=0; fi
    [ "$same" -ge 8 ] && return 0
    last="$cur"
    sleep 1
    i=$((i + 1))
  done
  return 1
}
if ! do_restart || ! stays_up; then
  if [ "$SWAPPED" = "yes" ] && [ -f "$BIN.bak" ]; then
    mv -f "$BIN.bak" "$BIN"
    do_restart || true
  fi
fi
'
READY="$DIR/.nezha-agent.ready.$$"
rm -f "$READY"
# A child of the agent dies with its cgroup when systemd restarts the service,
# before it can check the result. Run the helper as its own unit if possible.
if [ -d /run/systemd/system ] && command -v systemd-run >/dev/null 2>&1 &&
  systemd-run --collect --no-block /bin/sh -c "$RESTART_SH" _ "$READY" "$BIN" "$OLD_PID" "$SWAPPED" >/dev/null 2>&1; then
  i=0
  while [ ! -f "$READY" ] && [ "$i" -lt 10 ]; do
    sleep 1
    i=$((i + 1))
  done
  rm -f "$READY"
  READY=""
elif command -v setsid >/dev/null 2>&1; then
  setsid sh -c "$RESTART_SH" _ "$READY" "$BIN" "$OLD_PID" "$SWAPPED" >/dev/null 2>&1 </dev/null &
  i=0
  while [ ! -f "$READY" ] && [ "$i" -lt 40 ]; do
    sleep 0.05 2>/dev/null || sleep 1
    i=$((i + 1))
  done
  rm -f "$READY"
  READY=""
elif command -v systemd-run >/dev/null 2>&1; then
  systemd-run --no-block --on-active=1s systemctl restart nezha-agent >/dev/null 2>&1 || true
  READY=""
else
  nohup sh -c "$RESTART_SH" _ "$READY" "$BIN" "$OLD_PID" "$SWAPPED" >/dev/null 2>&1 </dev/null &
  sleep 1
  READY=""
fi
trap - EXIT
echo "UPGRADE_STAGED|$BIN|$NEW_VER"
`, downloadURL, expectedSHA256), nil
}

func cloneAgentUpgradeJob(job *AgentUpgradeJob) AgentUpgradeJob {
	cp := *job
	cp.Results = slices.Clone(job.Results)
	if job.FinishedAt != nil {
		t := *job.FinishedAt
		cp.FinishedAt = &t
	}
	return cp
}

func getLatestAgentUpgradeRelease(c *gin.Context) (AgentUpgradeRelease, error) {
	tag := strings.TrimSpace(c.Query("tag"))
	mirror, err := normalizeMirrorPrefix(c.Query("mirror_prefix"))
	if err != nil {
		return AgentUpgradeRelease{}, err
	}
	bypass := c.Query("refresh") == "1" || strings.EqualFold(c.Query("refresh"), "true")
	return fetchAgentUpgradeRelease(c.Request.Context(), tag, mirror, bypass)
}

func getAgentUpgradeJob(c *gin.Context) (AgentUpgradeJob, error) {
	id := strings.TrimSpace(c.Param("id"))
	agentUpgradeJobMu.Lock()
	defer agentUpgradeJobMu.Unlock()
	job, ok := agentUpgradeJobs[id]
	if !ok {
		return AgentUpgradeJob{}, errors.New("未找到对应的升级任务")
	}
	return cloneAgentUpgradeJob(job), nil
}

func startBatchAgentUpgrade(c *gin.Context) (AgentUpgradeJob, error) {
	if singleton.AIOpsShared == nil || singleton.ServerShared == nil {
		return AgentUpgradeJob{}, errors.New("服务端未就绪")
	}
	var req AgentUpgradeRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		return AgentUpgradeJob{}, err
	}
	ids := model.UniqueIDs(req.ServerIDs)
	if len(ids) == 0 {
		return AgentUpgradeJob{}, errors.New("请至少选择一台服务器")
	}
	mirror, err := normalizeMirrorPrefix(req.MirrorPrefix)
	if err != nil {
		return AgentUpgradeJob{}, err
	}
	release, err := fetchAgentUpgradeRelease(c.Request.Context(), req.Tag, mirror, false)
	if err != nil {
		return AgentUpgradeJob{}, err
	}
	jobID, err := randomHexToken(16)
	if err != nil {
		return AgentUpgradeJob{}, err
	}
	baseURL := panelUpgradeBaseURL(c)
	if req.UsePanelProxy && !agentUpgradeSafeURLRE.MatchString(baseURL) {
		return AgentUpgradeJob{}, fmt.Errorf("无效的面板下载地址：%s", baseURL)
	}

	results := make([]AgentUpgradeServerResult, len(ids))
	for i, sid := range ids {
		res := AgentUpgradeServerResult{ServerID: sid, Status: "pending"}
		if srv, ok := singleton.ServerShared.Get(sid); ok && srv != nil {
			res.Name = srv.Name
			snap := srv.RuntimeSnapshot()
			if snap.Host != nil {
				res.Platform = snap.Host.Platform
				res.Arch = snap.Host.Arch
				res.OldVersion = snap.Host.Version
			}
		} else {
			res.Name = fmt.Sprintf("#%d", sid)
			res.Status = "failed"
			res.Message = "服务器不存在"
		}
		results[i] = res
	}

	job := &AgentUpgradeJob{
		ID:            jobID,
		Tag:           release.Tag,
		TargetVersion: release.Version,
		UsePanelProxy: req.UsePanelProxy,
		StartedAt:     time.Now(),
		Results:       results,
	}

	agentUpgradeJobMu.Lock()
	now := time.Now()
	for k, v := range agentUpgradeJobs {
		if v.Done && v.FinishedAt != nil && now.Sub(*v.FinishedAt) > agentUpgradeJobTTL {
			delete(agentUpgradeJobs, k)
		}
	}
	if len(agentUpgradeJobs) >= agentUpgradeMaxJobs {
		var oldestID string
		var oldestAt time.Time
		for k, v := range agentUpgradeJobs {
			if v.Done && (oldestID == "" || v.StartedAt.Before(oldestAt)) {
				oldestID = k
				oldestAt = v.StartedAt
			}
		}
		if oldestID != "" {
			delete(agentUpgradeJobs, oldestID)
		}
	}
	agentUpgradeJobs[jobID] = job
	snap := cloneAgentUpgradeJob(job)
	agentUpgradeJobMu.Unlock()

	go executeAgentUpgradeJob(job, release, req.UsePanelProxy, baseURL, mirror, req.Force)
	return snap, nil
}

func updateUpgradeJobRow(job *AgentUpgradeJob, idx int, fn func(*AgentUpgradeServerResult)) {
	agentUpgradeJobMu.Lock()
	fn(&job.Results[idx])
	agentUpgradeJobMu.Unlock()
}

func executeAgentUpgradeJob(job *AgentUpgradeJob, release AgentUpgradeRelease, usePanelProxy bool, panelBaseURL, mirrorPrefix string, force bool) {
	defer func() {
		now := time.Now()
		agentUpgradeJobMu.Lock()
		job.Done = true
		job.FinishedAt = &now
		agentUpgradeJobMu.Unlock()
	}()

	sem := make(chan struct{}, agentUpgradeMaxConcurrency)
	var wg sync.WaitGroup
	for i := range job.Results {
		agentUpgradeJobMu.Lock()
		alreadyTerminal := job.Results[i].Status != "pending"
		sid := job.Results[i].ServerID
		agentUpgradeJobMu.Unlock()
		if alreadyTerminal {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, serverID uint64) {
			defer wg.Done()
			defer func() { <-sem }()
			upgradeSingleServer(job, idx, serverID, release, usePanelProxy, panelBaseURL, mirrorPrefix, force)
		}(i, sid)
	}
	wg.Wait()
}

func upgradeSingleServer(job *AgentUpgradeJob, idx int, serverID uint64, release AgentUpgradeRelease, usePanelProxy bool, panelBaseURL, mirrorPrefix string, force bool) {
	srv, ok := singleton.ServerShared.Get(serverID)
	if !ok || srv == nil {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = "服务器不存在"
		})
		return
	}
	if srv.GetTaskStream() == nil {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "offline"
			r.Message = "Agent TCP 控制通道离线"
		})
		return
	}
	snap := srv.RuntimeSnapshot()
	var oldVer, rawArch, platform string
	if snap.Host != nil {
		oldVer = snap.Host.Version
		rawArch = snap.Host.Arch
		platform = snap.Host.Platform
	}
	if strings.EqualFold(platform, "windows") || strings.EqualFold(platform, "darwin") {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = fmt.Sprintf("暂不支持自动升级 %s 平台", platform)
		})
		return
	}
	if !force && oldVer == release.Version {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "skipped"
			r.NewVersion = oldVer
			r.Message = "已是目标版本"
		})
		return
	}
	arch, ok := normalizeAgentArch(rawArch)
	if !ok {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = fmt.Sprintf("不支持的架构：%q", rawArch)
		})
		return
	}
	asset, ok := release.Assets[arch]
	if !ok {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = fmt.Sprintf("Release 缺少 linux/%s 资产", arch)
		})
		return
	}

	updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
		r.Status = "running"
		if usePanelProxy {
			r.Message = "面板拉取缓存并下发升级中..."
		} else {
			r.Message = "正在让节点下载并校验..."
		}
	})

	dlURL := applyMirrorPrefix(asset.DownloadURL, mirrorPrefix)
	if usePanelProxy {
		dlCtx, dlCancel := context.WithTimeout(context.Background(), agentUpgradeCmdTimeout)
		cachedPath, err := ensureCachedUpgradeAsset(dlCtx, release.Tag, asset, mirrorPrefix)
		dlCancel()
		if err != nil {
			updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
				r.Status = "failed"
				r.Message = err.Error()
			})
			return
		}
		tok, err := issueAgentUpgradeToken(cachedPath, asset.Name)
		if err != nil {
			updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
				r.Status = "failed"
				r.Message = err.Error()
			})
			return
		}
		dlURL = panelBaseURL + "/agent-upgrade/download/" + tok
	}

	script, err := buildAgentUpgradeScript(dlURL, asset.SHA256)
	if err != nil {
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = err.Error()
		})
		return
	}

	cmdCtx, cmdCancel := context.WithTimeout(context.Background(), agentUpgradeCmdTimeout)
	out, success, err := singleton.AIOpsShared.DispatchAgentCommand(cmdCtx, srv, script)
	cmdCancel()
	if err != nil || !success || !strings.Contains(out, "UPGRADE_STAGED|") {
		msg := strings.TrimSpace(out)
		if err != nil {
			msg = err.Error()
		}
		if len(msg) > 220 {
			msg = msg[:220] + "..."
		}
		if msg == "" {
			msg = "升级脚本执行失败（请确认未开启 disable_command_execute）"
		}
		log.Printf("NEZHA>> agent-upgrade server=%d (%s) status=failed: %s", serverID, srv.Name, msg)
		updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
			r.Status = "failed"
			r.Message = msg
		})
		return
	}

	updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
		r.Status = "verifying"
		r.Message = "校验通过，正在重启并等待重连..."
	})

	deadline := time.Now().Add(agentUpgradeVerifyTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(1 * time.Second)
		cur, ok := singleton.ServerShared.Get(serverID)
		if !ok || cur == nil {
			continue
		}
		curSnap := cur.RuntimeSnapshot()
		if curSnap.Host != nil && curSnap.Host.Version == release.Version {
			if oldVer != release.Version || (curSnap.Reporting && curSnap.LastActive.After(snap.LastActive)) {
				updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
					r.Status = "updated"
					r.NewVersion = curSnap.Host.Version
					r.Message = "升级成功"
				})
				return
			}
		}
	}
	if cur, ok := singleton.ServerShared.Get(serverID); ok && cur != nil && oldVer != release.Version {
		if curSnap := cur.RuntimeSnapshot(); curSnap.Reporting && curSnap.Host != nil && curSnap.Host.Version == oldVer {
			log.Printf("NEZHA>> agent-upgrade server=%d (%s) status=failed: still running %s", serverID, srv.Name, oldVer)
			updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
				r.Status = "failed"
				r.Message = "节点仍在运行旧版本 " + oldVer + "（新版本未能稳定启动时会自动回滚），请登录节点查看日志"
			})
			return
		}
	}
	log.Printf("NEZHA>> agent-upgrade server=%d (%s) status=dispatched (verify timeout after %s)", serverID, srv.Name, agentUpgradeVerifyTimeout)
	updateUpgradeJobRow(job, idx, func(r *AgentUpgradeServerResult) {
		r.Status = "dispatched"
		r.Message = "新版本已写入并触发重启，请稍后刷新确认"
	})
}
