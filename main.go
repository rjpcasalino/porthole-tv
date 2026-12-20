package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/*
var webFS embed.FS

type Config struct {
	Listen            string `json:"listen"`
	TvheadendURL      string `json:"tvheadend_url"`
	TvheadendUser     string `json:"tvheadend_user"`
	TvheadendPass     string `json:"tvheadend_pass"`
	JellyfinURL       string `json:"jellyfin_url"`
	JellyfinToken     string `json:"jellyfin_token"`
	JellyfinUserID    string `json:"jellyfin_user_id"`
	ForeverToonsURL   string `json:"forever_toons_url"`
	MpvBin            string `json:"mpv_bin"`
	MpvSocket         string `json:"mpv_socket"`
	SwayWorkspace     string `json:"sway_workspace"`
	RecordingsDir     string `json:"recordings_dir"`
	BuffleheadRecDest string `json:"bufflehead_rec_dest"`
}

type OTAChannel struct {
	Number      string `json:"number"`
	Name        string `json:"name"`
	TvgID       string `json:"tvg_id"`
	StreamURL   string `json:"stream_url"`
	NowTitle    string `json:"now_title,omitempty"`
	NowSubtitle string `json:"now_subtitle,omitempty"`
}

type MediaItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Subtitle  string `json:"subtitle,omitempty"`
	Year      int    `json:"year,omitempty"`
	Type      string `json:"type"`
	StreamURL string `json:"stream_url,omitempty"`
	ImageURL  string `json:"image_url,omitempty"`
	ChannelNo string `json:"channel_no,omitempty"`
}

const minFreeBytes uint64 = 2 << 30 // 2 GB safety floor

type Player struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	title      string
	url        string
	cfg        Config
	playing    bool
	recActive  bool
	recPath    string
	recFile    string
	recDir     string
	recStarted time.Time
	recStopCh  chan struct{}
}

func humanBytes(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func freeBytes(dir string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return st.Bavail * uint64(st.Bsize)
}

var reSafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func (p *Player) clearRecLocked() {
	if p.recStopCh != nil {
		close(p.recStopCh)
		p.recStopCh = nil
	}
	p.recActive = false
	p.recPath = ""
	p.recFile = ""
	p.recDir = ""
	p.recStarted = time.Time{}
}

func (p *Player) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.recActive {
		_ = p.sendIPCLocked(`{"command":["set_property","stream-record",""]}`)
		p.clearRecLocked()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.sendIPCLocked(`{"command":["quit"]}`)
		time.Sleep(150 * time.Millisecond)
		_ = p.cmd.Process.Kill()
		p.cmd = nil
	}
	p.playing = false
	p.title = ""
	p.url = ""
}

func (p *Player) Play(streamURL, title string) error {
	p.Stop()
	p.mu.Lock()
	defer p.mu.Unlock()

	_ = os.Remove(p.cfg.MpvSocket)
	osdPath := "/tmp/porthole-osd.lua"
	if luaBytes, err := webFS.ReadFile("web/porthole-osd.lua"); err == nil {
		_ = os.WriteFile(osdPath, luaBytes, 0644)
	}
	args := []string{
		"--no-border",
		"--no-terminal",
		"--msg-level=all=warn",
		"--osc=no",
		"--script=" + osdPath,
		"--profile=fast",
		"--vo=gpu",
		"--hwdec=drm-copy,v4l2m2m-copy,auto-copy",
		"--hwdec-codecs=h264,hevc",
		"--deinterlace=auto",
		"--framedrop=vo",
		"--cache=yes",
		"--cache-pause-initial=yes",
		"--cache-pause-wait=1",
		"--demuxer-max-bytes=32M",
		"--force-window=immediate",
		"--keep-open=no",
		"--user-agent=Mozilla/5.0",
		"--title=porthole-tv: " + title,
		"--input-ipc-server=" + p.cfg.MpvSocket,
	}
	if isLiveStreamURL(streamURL) {
		args = append(args, "--loop-file=inf")
	}
	args = append(args, streamURL)
	cmd := exec.Command(p.cfg.MpvBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	p.cmd = cmd
	p.title = title
	p.url = streamURL
	p.playing = true

	if p.cfg.SwayWorkspace != "" {
		_ = exec.Command("swaymsg", "workspace number "+p.cfg.SwayWorkspace).Run()
	}

	go func(c *exec.Cmd) {
		_ = c.Wait()
		p.mu.Lock()
		if p.cmd == c {
			p.clearRecLocked()
			p.cmd = nil
			p.playing = false
			p.title = ""
			p.url = ""
			if p.cfg.SwayWorkspace != "" {
				_ = exec.Command("swaymsg", "workspace number 1").Run()
			}
		}
		p.mu.Unlock()
	}(cmd)
	return nil
}

func (p *Player) sendIPCLocked(payload string) error {
	conn, err := net.DialTimeout("unix", p.cfg.MpvSocket, 500*time.Millisecond)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte(payload + "\n"))
	return err
}

func (p *Player) Control(action string) error {
	if action == "stop" {
		p.Stop()
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.playing {
		return nil
	}
	switch action {
	case "pause":
		return p.sendIPCLocked(`{"command":["cycle","pause"]}`)
	case "vol_up":
		return p.sendIPCLocked(`{"command":["add","volume",5]}`)
	case "vol_down":
		return p.sendIPCLocked(`{"command":["add","volume",-5]}`)
	case "seek_fwd":
		return p.sendIPCLocked(`{"command":["seek",15,"relative"]}`)
	case "seek_back":
		return p.sendIPCLocked(`{"command":["seek",-15,"relative"]}`)
	case "cc":
		return p.sendIPCLocked(`{"command":["cycle","sub-visibility"]}`)
	default:
		return fmt.Errorf("unknown action: %s", action)
	}
}

func (p *Player) StartRecord(dir string) (map[string]any, error) {
	p.mu.Lock()
	if !p.playing || p.cmd == nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("nothing is currently playing")
	}
	if p.recActive {
		p.mu.Unlock()
		return p.Status(), nil
	}
	targetDir := strings.TrimSpace(dir)
	if targetDir == "" {
		targetDir = p.cfg.RecordingsDir
	}
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("mkdir %s: %w", targetDir, err)
	}
	if free := freeBytes(targetDir); free > 0 && free < minFreeBytes {
		p.mu.Unlock()
		return nil, fmt.Errorf("low disk space (%s free, need at least 2 GB)", humanBytes(free))
	}

	safe := strings.Trim(reSafeName.ReplaceAllString(p.title, "_"), "._-")
	if safe == "" {
		safe = "stream"
	}
	if len(safe) > 48 {
		safe = safe[:48]
	}
	ext := ".mkv"
	if isLiveStreamURL(p.url) {
		ext = ".ts"
	}
	fname := fmt.Sprintf("%s_%s%s", time.Now().Format("2006-01-02_15-04-05"), safe, ext)
	fullPath := filepath.Join(targetDir, fname)

	cmdBytes, _ := json.Marshal(map[string]any{
		"command": []any{"set_property", "stream-record", fullPath},
	})
	if err := p.sendIPCLocked(string(cmdBytes)); err != nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("mpv ipc: %w", err)
	}
	p.recActive = true
	p.recPath = fullPath
	p.recFile = fname
	p.recDir = targetDir
	p.recStarted = time.Now()
	stopCh := make(chan struct{})
	p.recStopCh = stopCh
	p.mu.Unlock()

	// Low-disk safety watchdog: auto-stop if free space drops below 2 GB
	go func(watchDir string, ch chan struct{}) {
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ch:
				return
			case <-tk.C:
				if free := freeBytes(watchDir); free > 0 && free < minFreeBytes {
					log.Printf("low disk space (%s free) in %s, auto-stopping recording", humanBytes(free), watchDir)
					p.StopRecord()
					p.mu.Lock()
					_ = p.sendIPCLocked(`{"command":["show-text","Recording stopped: low disk space (<2 GB free)",4000]}`)
					p.mu.Unlock()
					return
				}
			}
		}
	}(targetDir, stopCh)

	return p.Status(), nil
}

func (p *Player) StopRecord() map[string]any {
	p.mu.Lock()
	if p.recActive {
		_ = p.sendIPCLocked(`{"command":["set_property","stream-record",""]}`)
		p.clearRecLocked()
	}
	p.mu.Unlock()
	return p.Status()
}

func (p *Player) ToggleRecord(dir string) (map[string]any, error) {
	p.mu.Lock()
	active := p.recActive
	p.mu.Unlock()
	if active {
		return p.StopRecord(), nil
	}
	return p.StartRecord(dir)
}

func (p *Player) Status() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	recDir := p.recDir
	if recDir == "" {
		recDir = p.cfg.RecordingsDir
	}
	free := freeBytes(recDir)
	var recBytes uint64
	var elapsed int64
	if p.recActive && p.recPath != "" {
		if fi, err := os.Stat(p.recPath); err == nil {
			recBytes = uint64(fi.Size())
		}
		elapsed = int64(time.Since(p.recStarted).Seconds())
	}
	return map[string]any{
		"playing": p.playing,
		"title":   p.title,
		"url":     p.url,
		"recording": map[string]any{
			"active":          p.recActive,
			"file":            p.recFile,
			"dir":             recDir,
			"bytes":           recBytes,
			"human_size":      humanBytes(recBytes),
			"elapsed_sec":     elapsed,
			"free_bytes":      free,
			"free_human":      humanBytes(free),
			"bufflehead_dest": p.cfg.BuffleheadRecDest,
		},
	}
}

var httpClient = &http.Client{Timeout: 8 * time.Second}
var fastHTTPClient = &http.Client{Timeout: 2 * time.Second}

func isLiveStreamURL(u string) bool {
	return strings.Contains(u, ":9981/") ||
		strings.Contains(u, ".m3u8") ||
		strings.Contains(u, ":34400/") ||
		strings.Contains(u, ":8097/") ||
		strings.Contains(u, "toons.home.arpa") ||
		strings.HasSuffix(u, "/stream.ts")
}

func fetchForeverToons(baseURL string) *OTAChannel {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil
	}
	ch := &OTAChannel{
		Number:    "99.1",
		Name:      "Forever Toons",
		TvgID:     "forever-toons.home.arpa",
		StreamURL: base + "/stream.ts",
		NowTitle:  "24/7 Classic Cartoons",
	}
	resp, err := fastHTTPClient.Get(base + "/api/status")
	if err != nil {
		return ch
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ch
	}
	var st struct {
		NowPlaying *struct {
			Title     string `json:"title"`
			Series    string `json:"series"`
			Season    int    `json:"season"`
			Episode   int    `json:"episode"`
			Year      int    `json:"year"`
			BlockName string `json:"block_name"`
		} `json:"now_playing"`
	}
	if json.NewDecoder(resp.Body).Decode(&st) == nil && st.NowPlaying != nil && st.NowPlaying.Title != "" {
		np := st.NowPlaying
		label := np.Title
		if np.Season > 0 && np.Episode > 0 {
			label = fmt.Sprintf("S%02dE%02d — %s", np.Season, np.Episode, np.Title)
		}
		if np.Series != "" {
			if np.Year > 0 {
				label = fmt.Sprintf("%s (%s, %d)", label, np.Series, np.Year)
			} else {
				label = fmt.Sprintf("%s (%s)", label, np.Series)
			}
		}
		ch.NowTitle = label
		ch.NowSubtitle = np.BlockName
	}
	return ch
}

func defaultRecordingsDir() string {
	if v := strings.TrimSpace(os.Getenv("PORTHOLE_RECORDINGS_DIR")); v != "" {
		return v
	}
	if st, err := os.Stat("/mnt/usb"); err == nil && st.IsDir() {
		return "/mnt/usb/recordings"
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "Videos", "porthole-tv")
	}
	return "/tmp/porthole-tv-recordings"
}

func loadConfig(path string) Config {
	cfg := Config{
		Listen:            "127.0.0.1:8097",
		TvheadendURL:      "http://192.168.12.92:9981",
		JellyfinURL:       "http://192.168.12.122:8096",
		ForeverToonsURL:   "https://toons.home.arpa",
		MpvBin:            "mpv",
		MpvSocket:         "/tmp/porthole-tv-mpv.sock",
		SwayWorkspace:     "2",
		RecordingsDir:     defaultRecordingsDir(),
		BuffleheadRecDest: "bufflehead:/mnt/mybook/media/Recordings/",
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cfg)
	}
	if v := os.Getenv("FOREVER_TOONS_URL"); v != "" {
		cfg.ForeverToonsURL = v
	}
	if v := os.Getenv("PORTHOLE_RECORDINGS_DIR"); v != "" {
		cfg.RecordingsDir = v
	}
	if v := os.Getenv("PORTHOLE_TV_LISTEN"); v != "" {
		cfg.Listen = v
	}
	if v := os.Getenv("JELLYFIN_TOKEN"); v != "" {
		cfg.JellyfinToken = v
	}
	if v := os.Getenv("JELLYFIN_USER_ID"); v != "" {
		cfg.JellyfinUserID = v
	}
	cfg.TvheadendURL = strings.TrimRight(cfg.TvheadendURL, "/")
	cfg.JellyfinURL = strings.TrimRight(cfg.JellyfinURL, "/")
	cfg.ForeverToonsURL = strings.TrimRight(cfg.ForeverToonsURL, "/")
	return cfg
}

var (
	reTvgID   = regexp.MustCompile(`tvg-id="([^"]*)"`)
	reTvgChno = regexp.MustCompile(`tvg-chno="([^"]*)"`)
)

func parseChno(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 999999
	}
	return f
}

func fetchOTA(tvhURL string) ([]OTAChannel, error) {
	resp, err := httpClient.Get(tvhURL + "/playlist/channels")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var channels []OTAChannel
	seen := map[string]bool{}
	scanner := bufio.NewScanner(resp.Body)
	var cur *OTAChannel
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "#EXTINF:") {
			c := OTAChannel{}
			if m := reTvgID.FindStringSubmatch(line); len(m) > 1 {
				c.TvgID = m[1]
			}
			if m := reTvgChno.FindStringSubmatch(line); len(m) > 1 {
				c.Number = m[1]
			}
			if idx := strings.LastIndex(line, ","); idx != -1 {
				c.Name = strings.TrimSpace(line[idx+1:])
			}
			cur = &c
		} else if cur != nil && line != "" && !strings.HasPrefix(line, "#") {
			cur.StreamURL = line
			key := cur.Number
			if key == "" {
				key = cur.Name
			}
			if !seen[key] {
				seen[key] = true
				channels = append(channels, *cur)
			}
			cur = nil
		}
	}

	// Merge Now Playing EPG (best-effort)
	if epgResp, err := httpClient.Get(tvhURL + "/api/epg/events/grid?mode=now&limit=200"); err == nil {
		defer epgResp.Body.Close()
		var grid struct {
			Entries []struct {
				ChannelUUID   string `json:"channelUuid"`
				ChannelNumber string `json:"channelNumber"`
				Title         string `json:"title"`
				Subtitle      string `json:"subtitle"`
			} `json:"entries"`
		}
		if json.NewDecoder(epgResp.Body).Decode(&grid) == nil {
			byUUID := map[string][2]string{}
			byNo := map[string][2]string{}
			for _, e := range grid.Entries {
				byUUID[e.ChannelUUID] = [2]string{e.Title, e.Subtitle}
				byNo[e.ChannelNumber] = [2]string{e.Title, e.Subtitle}
			}
			for i := range channels {
				if v, ok := byUUID[channels[i].TvgID]; ok {
					channels[i].NowTitle, channels[i].NowSubtitle = v[0], v[1]
				} else if v, ok := byNo[channels[i].Number]; ok {
					channels[i].NowTitle, channels[i].NowSubtitle = v[0], v[1]
				}
			}
		}
	}

	sort.Slice(channels, func(i, j int) bool {
		return parseChno(channels[i].Number) < parseChno(channels[j].Number)
	})
	return channels, nil
}

func jfGet(cfg Config, endpoint string, out any) error {
	req, err := http.NewRequest("GET", cfg.JellyfinURL+endpoint, nil)
	if err != nil {
		return err
	}
	if cfg.JellyfinToken != "" {
		req.Header.Set("Authorization", fmt.Sprintf(`MediaBrowser Token="%s"`, cfg.JellyfinToken))
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("jellyfin %s returned %d", endpoint, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	cfgPath := flag.String("config", "/etc/porthole-tv/config.json", "path to config.json")
	flag.Parse()

	cfg := loadConfig(*cfgPath)
	player := &Player{cfg: cfg}

	mux := http.NewServeMux()

	mux.HandleFunc("/api/ota", func(w http.ResponseWriter, r *http.Request) {
		ch, err := fetchOTA(cfg.TvheadendURL)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		if ft := fetchForeverToons(cfg.ForeverToonsURL); ft != nil {
			ch = append(ch, *ft)
		}
		writeJSON(w, ch)
	})

	mux.HandleFunc("/api/iptv", func(w http.ResponseWriter, r *http.Request) {
		// Fast path: direct M3U playlist (skips Jellyfin PlaybackInfo / :34400 proxy latency)
		if f, err := os.Open("/etc/porthole-tv/channels.m3u"); err == nil {
			defer f.Close()
			var out []MediaItem
			scanner := bufio.NewScanner(f)
			var cur *MediaItem
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if strings.HasPrefix(line, "#EXTINF:") {
					it := MediaItem{Type: "LiveTv"}
					if m := reTvgChno.FindStringSubmatch(line); len(m) > 1 {
						it.ChannelNo = m[1]
					}
					if idx := strings.LastIndex(line, ","); idx != -1 {
						it.Name = strings.TrimSpace(line[idx+1:])
					}
					cur = &it
				} else if cur != nil && line != "" && !strings.HasPrefix(line, "#") {
					cur.StreamURL = line
					out = append(out, *cur)
					cur = nil
				}
			}
			// Best-effort merge of Now Playing EPG from Jellyfin LiveTv/Channels
			if cfg.JellyfinToken != "" {
				var res struct {
					Items []struct {
						Name           string `json:"Name"`
						Number         string `json:"Number"`
						CurrentProgram struct {
							Name string `json:"Name"`
						} `json:"CurrentProgram"`
					} `json:"Items"`
				}
				ep := "/LiveTv/Channels"
				if cfg.JellyfinUserID != "" {
					ep += "?UserId=" + url.QueryEscape(cfg.JellyfinUserID)
				}
				if jfGet(cfg, ep, &res) == nil {
					byNo := map[string]string{}
					byName := map[string]string{}
					for _, it := range res.Items {
						if it.CurrentProgram.Name != "" {
							byNo[it.Number] = it.CurrentProgram.Name
							byName[strings.ToLower(it.Name)] = it.CurrentProgram.Name
						}
					}
					for i := range out {
						if v := byNo[out[i].ChannelNo]; v != "" {
							out[i].Subtitle = v
						} else if v := byName[strings.ToLower(out[i].Name)]; v != "" {
							out[i].Subtitle = v
						}
					}
				}
			}
			// Always keep Forever Toons (99.1) live-updated and pinned at the top
			if ft := fetchForeverToons(cfg.ForeverToonsURL); ft != nil {
				ftItem := MediaItem{
					ID:        "forever-toons",
					Name:      ft.Name,
					Subtitle:  ft.NowTitle,
					ChannelNo: ft.Number,
					Type:      "LiveTv",
					StreamURL: ft.StreamURL,
				}
				found := false
				for i := range out {
					if out[i].ChannelNo == ft.Number || strings.Contains(strings.ToLower(out[i].Name), "forever toons") {
						out[i].Subtitle = ft.NowTitle
						out[i].StreamURL = ft.StreamURL
						found = true
						break
					}
				}
				if !found {
					out = append([]MediaItem{ftItem}, out...)
				}
			}
			writeJSON(w, out)
			return
		}
		if cfg.JellyfinToken == "" {
			writeJSON(w, []MediaItem{})
			return
		}
		var res struct {
			Items []struct {
				ID             string `json:"Id"`
				Name           string `json:"Name"`
				Number         string `json:"Number"`
				CurrentProgram struct {
					Name string `json:"Name"`
				} `json:"CurrentProgram"`
			} `json:"Items"`
		}
		ep := "/LiveTv/Channels?EnableImageTypes=Primary"
		if cfg.JellyfinUserID != "" {
			ep += "&UserId=" + url.QueryEscape(cfg.JellyfinUserID)
		}
		if err := jfGet(cfg, ep, &res); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		// Build set of OTA channel numbers to avoid duplicating nintendo OTA channels
		otaSet := map[string]bool{}
		if ota, err := fetchOTA(cfg.TvheadendURL); err == nil {
			for _, c := range ota {
				otaSet[c.Number] = true
			}
		}
		var out []MediaItem
		for _, it := range res.Items {
			if otaSet[it.Number] {
				continue
			}
			out = append(out, MediaItem{
				ID:        it.ID,
				Name:      it.Name,
				Subtitle:  it.CurrentProgram.Name,
				ChannelNo: it.Number,
				Type:      "LiveTv",
				ImageURL:  "/api/img/" + it.ID,
				StreamURL: "jellyfin-live://" + it.ID,
			})
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/movies", func(w http.ResponseWriter, r *http.Request) {
		if cfg.JellyfinToken == "" || cfg.JellyfinUserID == "" {
			writeJSON(w, []MediaItem{})
			return
		}
		var res struct {
			Items []struct {
				ID             string `json:"Id"`
				Name           string `json:"Name"`
				ProductionYear int    `json:"ProductionYear"`
			} `json:"Items"`
		}
		ep := fmt.Sprintf("/Users/%s/Items?IncludeItemTypes=Movie&Recursive=true&SortBy=DateCreated&SortOrder=Descending&Limit=100", url.PathEscape(cfg.JellyfinUserID))
		if err := jfGet(cfg, ep, &res); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		out := make([]MediaItem, 0, len(res.Items))
		for _, it := range res.Items {
			out = append(out, MediaItem{
				ID:        it.ID,
				Name:      it.Name,
				Year:      it.ProductionYear,
				Type:      "Movie",
				ImageURL:  "/api/img/" + it.ID,
				StreamURL: fmt.Sprintf("%s/Videos/%s/stream?static=true&api_key=%s", cfg.JellyfinURL, it.ID, url.QueryEscape(cfg.JellyfinToken)),
			})
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/shows", func(w http.ResponseWriter, r *http.Request) {
		if cfg.JellyfinToken == "" || cfg.JellyfinUserID == "" {
			writeJSON(w, []MediaItem{})
			return
		}
		var res struct {
			Items []struct {
				ID             string `json:"Id"`
				Name           string `json:"Name"`
				ProductionYear int    `json:"ProductionYear"`
			} `json:"Items"`
		}
		ep := fmt.Sprintf("/Users/%s/Items?IncludeItemTypes=Series&Recursive=true&SortBy=SortName&SortOrder=Ascending&Limit=100", url.PathEscape(cfg.JellyfinUserID))
		if err := jfGet(cfg, ep, &res); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		out := make([]MediaItem, 0, len(res.Items))
		for _, it := range res.Items {
			out = append(out, MediaItem{
				ID:       it.ID,
				Name:     it.Name,
				Year:     it.ProductionYear,
				Type:     "Series",
				ImageURL: "/api/img/" + it.ID,
			})
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/episodes", func(w http.ResponseWriter, r *http.Request) {
		seriesID := r.URL.Query().Get("seriesId")
		if seriesID == "" || cfg.JellyfinToken == "" || cfg.JellyfinUserID == "" {
			writeJSON(w, []MediaItem{})
			return
		}
		var res struct {
			Items []struct {
				ID                string `json:"Id"`
				Name              string `json:"Name"`
				ParentIndexNumber int    `json:"ParentIndexNumber"`
				IndexNumber       int    `json:"IndexNumber"`
			} `json:"Items"`
		}
		ep := fmt.Sprintf("/Shows/%s/Episodes?UserId=%s&Limit=200", url.PathEscape(seriesID), url.QueryEscape(cfg.JellyfinUserID))
		if err := jfGet(cfg, ep, &res); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		out := make([]MediaItem, 0, len(res.Items))
		for _, it := range res.Items {
			out = append(out, MediaItem{
				ID:        it.ID,
				Name:      fmt.Sprintf("S%02dE%02d — %s", it.ParentIndexNumber, it.IndexNumber, it.Name),
				Type:      "Episode",
				StreamURL: fmt.Sprintf("%s/Videos/%s/stream?static=true&api_key=%s", cfg.JellyfinURL, it.ID, url.QueryEscape(cfg.JellyfinToken)),
			})
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("/api/img/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/img/")
		if id == "" {
			http.NotFound(w, r)
			return
		}
		imgURL := fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=300&quality=80", cfg.JellyfinURL, url.PathEscape(id))
		resp, err := httpClient.Get(imgURL)
		if err != nil || resp.StatusCode != 200 {
			http.NotFound(w, r)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = io.Copy(w, resp.Body)
	})

	mux.HandleFunc("/api/play", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return
		}
		var body struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.URL == "" {
			http.Error(w, "invalid body", 400)
			return
		}
		playURL := body.URL
		if strings.HasPrefix(playURL, "jellyfin-live://") {
			itemID := strings.TrimPrefix(playURL, "jellyfin-live://")
			reqBody := fmt.Sprintf(`{"UserId":%q,"AutoOpenLiveStream":true}`, cfg.JellyfinUserID)
			req, err := http.NewRequest("POST", fmt.Sprintf("%s/Items/%s/PlaybackInfo", cfg.JellyfinURL, url.PathEscape(itemID)), strings.NewReader(reqBody))
			if err == nil {
				req.Header.Set("Authorization", fmt.Sprintf(`MediaBrowser Token="%s"`, cfg.JellyfinToken))
				req.Header.Set("Content-Type", "application/json")
				if resp, err := httpClient.Do(req); err == nil {
					defer resp.Body.Close()
					var pb struct {
						MediaSources []struct {
							Path string `json:"Path"`
						} `json:"MediaSources"`
					}
					if json.NewDecoder(resp.Body).Decode(&pb) == nil && len(pb.MediaSources) > 0 && pb.MediaSources[0].Path != "" {
						playURL = pb.MediaSources[0].Path
					}
				}
			}
		}
		if err := player.Play(playURL, body.Title); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, player.Status())
	})

	mux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return
		}
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", 400)
			return
		}
		if err := player.Control(body.Action); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, player.Status())
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, player.Status())
	})

	mux.HandleFunc("/api/control/stop", func(w http.ResponseWriter, r *http.Request) {
		player.Stop()
		if cfg.SwayWorkspace != "" {
			_ = exec.Command("swaymsg", "workspace number 1").Run()
		}
		writeJSON(w, player.Status())
	})

	stepChannel := func(delta int) (map[string]any, error) {
		ota, err := fetchOTA(cfg.TvheadendURL)
		if err != nil || len(ota) == 0 {
			return nil, fmt.Errorf("no OTA channels")
		}
		curURL := player.Status()["url"].(string)
		idx := 0
		for i, c := range ota {
			if c.StreamURL == curURL {
				idx = (i + delta + len(ota)) % len(ota)
				break
			}
		}
		ch := ota[idx]
		title := ch.Number + " " + ch.Name
		if ch.NowTitle != "" {
			title += " — " + ch.NowTitle
		}
		if err := player.Play(ch.StreamURL, title); err != nil {
			return nil, err
		}
		return player.Status(), nil
	}

	mux.HandleFunc("/api/channel/next", func(w http.ResponseWriter, r *http.Request) {
		st, err := stepChannel(1)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, st)
	})

	mux.HandleFunc("/api/channel/prev", func(w http.ResponseWriter, r *http.Request) {
		st, err := stepChannel(-1)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, st)
	})

	mux.HandleFunc("/api/record/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Dir string `json:"dir"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		st, err := player.StartRecord(body.Dir)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, st)
	})

	mux.HandleFunc("/api/record/stop", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, player.StopRecord())
	})

	mux.HandleFunc("/api/record/toggle", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Dir string `json:"dir"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		st, err := player.ToggleRecord(body.Dir)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, st)
	})

	mux.HandleFunc("/api/recordings", func(w http.ResponseWriter, r *http.Request) {
		dir := strings.TrimSpace(r.URL.Query().Get("dir"))
		if dir == "" {
			dir = cfg.RecordingsDir
		}
		_ = os.MkdirAll(dir, 0755)
		entries, err := os.ReadDir(dir)
		if err != nil {
			writeJSON(w, map[string]any{"dir": dir, "free_human": humanBytes(freeBytes(dir)), "bufflehead_dest": cfg.BuffleheadRecDest, "items": []any{}})
			return
		}
		type recItem struct {
			Name      string `json:"name"`
			Path      string `json:"path"`
			Bytes     uint64 `json:"bytes"`
			HumanSize string `json:"human_size"`
			ModTime   string `json:"mod_time"`
			modUnix   int64
		}
		var items []recItem
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			items = append(items, recItem{
				Name:      e.Name(),
				Path:      filepath.Join(dir, e.Name()),
				Bytes:     uint64(fi.Size()),
				HumanSize: humanBytes(uint64(fi.Size())),
				ModTime:   fi.ModTime().Format("2006-01-02 15:04"),
				modUnix:   fi.ModTime().Unix(),
			})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].modUnix > items[j].modUnix })
		writeJSON(w, map[string]any{
			"dir":             dir,
			"free_bytes":      freeBytes(dir),
			"free_human":      humanBytes(freeBytes(dir)),
			"bufflehead_dest": cfg.BuffleheadRecDest,
			"items":           items,
		})
	})

	mux.HandleFunc("/api/recordings/send", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return
		}
		var body struct {
			File string `json:"file"`
			Dir  string `json:"dir"`
			Dest string `json:"dest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.File == "" {
			http.Error(w, "invalid body", 400)
			return
		}
		dir := strings.TrimSpace(body.Dir)
		if dir == "" {
			dir = cfg.RecordingsDir
		}
		dest := strings.TrimSpace(body.Dest)
		if dest == "" {
			dest = cfg.BuffleheadRecDest
		}
		src := filepath.Join(dir, filepath.Base(body.File))
		if _, err := os.Stat(src); err != nil {
			http.Error(w, "file not found", 404)
			return
		}
		go func(srcPath, dst string) {
			if idx := strings.Index(dst, ":"); idx > 0 {
				host := dst[:idx]
				remoteDir := dst[idx+1:]
				_ = exec.Command("ssh", "-o", "BatchMode=yes", host, "mkdir -p "+remoteDir).Run()
			}
			if out, err := exec.Command("scp", "-o", "BatchMode=yes", srcPath, dst).CombinedOutput(); err != nil {
				log.Printf("scp %s -> %s failed: %v (%s)", srcPath, dst, err, strings.TrimSpace(string(out)))
			} else {
				log.Printf("scp %s -> %s complete", srcPath, dst)
			}
		}(src, dest)
		writeJSON(w, map[string]any{"status": "copying", "src": src, "dest": dest})
	})

	mux.HandleFunc("/api/recordings/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" {
			http.Error(w, "DELETE required", 405)
			return
		}
		name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/api/recordings/"))
		if name == "" || name == "." || name == "/" {
			http.Error(w, "invalid filename", 400)
			return
		}
		dir := strings.TrimSpace(r.URL.Query().Get("dir"))
		if dir == "" {
			dir = cfg.RecordingsDir
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			http.Error(w, err.Error(), 404)
			return
		}
		writeJSON(w, map[string]any{"deleted": name})
	})

	mux.HandleFunc("/api/signal", func(w http.ResponseWriter, r *http.Request) {
		if cfg.TvheadendUser == "" || cfg.TvheadendPass == "" {
			writeJSON(w, map[string]any{})
			return
		}
		out, err := exec.Command("curl", "-s", "--digest", "-u", cfg.TvheadendUser+":"+cfg.TvheadendPass, cfg.TvheadendURL+"/api/status/inputs").Output()
		if err != nil {
			writeJSON(w, map[string]any{})
			return
		}
		var res struct {
			Entries []struct {
				Input       string  `json:"input"`
				Subs        int     `json:"subs"`
				Signal      float64 `json:"signal"`
				SignalScale int     `json:"signal_scale"`
				SNR         float64 `json:"snr"`
				SNRScale    int     `json:"snr_scale"`
				TE          int     `json:"te"`
				CC          int     `json:"cc"`
			} `json:"entries"`
		}
		if json.Unmarshal(out, &res) == nil {
			for _, e := range res.Entries {
				if e.Subs > 0 {
					sigStr := fmt.Sprintf("%.0f%%", e.Signal)
					if e.SignalScale == 1 {
						sigStr = fmt.Sprintf("%.0f%%", e.Signal*100.0/65535.0)
					} else if e.SignalScale == 2 {
						sigStr = fmt.Sprintf("%.1f dBm", e.Signal/1000.0)
					}
					snrDB := e.SNR
					if e.SNRScale == 2 {
						snrDB = e.SNR / 1000.0
					}
					writeJSON(w, map[string]any{
						"tuner":  e.Input,
						"signal": sigStr,
						"snr_db": fmt.Sprintf("%.1f", snrDB),
						"te":     e.TE,
						"cc":     e.CC,
					})
					return
				}
			}
		}
		writeJSON(w, map[string]any{})
	})

	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServer(http.FS(sub)))

	log.Printf("porthole-tv listening on http://%s", cfg.Listen)
	log.Fatal(http.ListenAndServe(cfg.Listen, mux))
}
