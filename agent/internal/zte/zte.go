package zte

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// State reports the outcome of one ZTE Mesh poll.
type State int

const (
	StateOK State = iota
	StatePaused
	StateFailed
)

const (
	httpTimeout    = 8 * time.Second
	pauseDuration  = 5 * time.Minute
	minSessionLife = 3 * time.Minute
	maxRespBytes   = 2 << 20
)

// Unit describes one ZTE Mesh router (controller or satellite agent).
type Unit struct {
	InstID        string
	Role          string // "controller" or "agent"
	Name          string
	Model         string
	MAC           string
	IP            string
	ParentID      string
	AccessType    string // "ETH", "Connecting", etc.
	LinkSpeedMbps int
	Channel24g    int
	Channel5g     int
	Online        bool
}

// Station describes one client connected to a ZTE Mesh unit.
type Station struct {
	MAC           string
	IP            string
	Name          string
	ParentID      string
	SSID          string
	Band          string // "2.4g", "5g", or "wired"
	Channel       int
	RSSI          int
	SNR           int
	LinkSpeedMbps int
	AssocTimeSec  int64
	RxMbps        float64
	TxMbps        float64
	WirelessMode  string
	Online        bool
}

// Mesh is a snapshot returned by one poll of the ZTE Mesh controller.
type Mesh struct {
	Units    []Unit
	Stations []Station
}

// Source polls a ZTE Mesh controller over its local HTTP web API.
type Source struct {
	mu           sync.Mutex
	client       *http.Client
	loggedInAt   time.Time
	pauseUntil   time.Time
	baseURL      string // test override; empty derives http://<host>
}

// Poll fetches all AP units and associated clients from the ZTE Mesh controller.
func (s *Source) Poll(ctx context.Context, host, passwordFile string, now time.Time) (Mesh, State) {
	host = strings.TrimSpace(host)
	passwordFile = strings.TrimSpace(passwordFile)
	if host == "" || passwordFile == "" {
		return Mesh{}, StateFailed
	}

	s.mu.Lock()
	if now.Before(s.pauseUntil) {
		s.mu.Unlock()
		return Mesh{}, StatePaused
	}
	base := s.baseURL
	if base == "" {
		base = "http://" + host
	}
	client := s.httpClientLocked()
	hasSession := !s.loggedInAt.IsZero()
	sessionAge := now.Sub(s.loggedInAt)
	s.mu.Unlock()

	if hasSession {
		mesh, err := fetchMesh(ctx, client, base)
		if err == nil {
			return mesh, StateOK
		}
		if errors.Is(err, errSessionExpired) && sessionAge < minSessionLife {
			// Another user likely logged into the ZTE web UI; back off politely.
			s.mu.Lock()
			s.loggedInAt = time.Time{}
			s.pauseUntil = now.Add(pauseDuration)
			s.client = nil
			s.mu.Unlock()
			return Mesh{}, StatePaused
		}
	}

	password, err := readPassword(passwordFile)
	if err != nil || password == "" {
		return Mesh{}, StateFailed
	}

	s.mu.Lock()
	s.client = nil
	client = s.httpClientLocked()
	s.mu.Unlock()

	preempted, err := login(ctx, client, base, password)
	if preempted {
		s.mu.Lock()
		s.loggedInAt = time.Time{}
		s.pauseUntil = now.Add(pauseDuration)
		s.client = nil
		s.mu.Unlock()
		return Mesh{}, StatePaused
	}
	if err != nil {
		return Mesh{}, StateFailed
	}

	mesh, err := fetchMesh(ctx, client, base)
	if err != nil {
		return Mesh{}, StateFailed
	}

	s.mu.Lock()
	s.loggedInAt = now
	s.mu.Unlock()
	return mesh, StateOK
}

func (s *Source) httpClientLocked() *http.Client {
	if s.client != nil {
		return s.client
	}
	jar, _ := cookiejar.New(nil)
	s.client = &http.Client{
		Jar:     jar,
		Timeout: httpTimeout,
	}
	return s.client
}

func readPassword(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

var errSessionExpired = errors.New("zte session expired")

func login(ctx context.Context, client *http.Client, base, password string) (preempted bool, err error) {
	body, err := doGet(ctx, client, base+"/?_type=loginsceneData&_tag=login_token_json")
	if err != nil {
		return false, err
	}
	var tok struct {
		LoginToken   string `json:"logintoken"`
		SessionToken string `json:"_sessionToken"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.LoginToken == "" {
		return false, errors.New("zte: invalid login token response")
	}

	sum := sha256.Sum256([]byte(password + tok.LoginToken))
	form := url.Values{
		"Username":       {"user"},
		"Password":       {hex.EncodeToString(sum[:])},
		"action":         {"login"},
		"Frm_Logintoken": {""},
		"captchaCode":    {""},
		"_sessionTOKEN":  {tok.SessionToken},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/?_type=loginData&_tag=login_entry", strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	resBody, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return false, err
	}

	var loginRes struct {
		NeedRefresh bool   `json:"login_need_refresh"`
		SessToken   string `json:"sess_token"`
		ErrType     string `json:"loginErrType"`
		Preempt     any    `json:"preempt"`
	}
	if err := json.Unmarshal(resBody, &loginRes); err != nil {
		return false, err
	}
	if strings.Contains(strings.ToLower(loginRes.ErrType), "preempt") || loginRes.Preempt != nil {
		return true, nil
	}
	if !loginRes.NeedRefresh && loginRes.SessToken == "" {
		return false, errors.New("zte: login rejected: " + loginRes.ErrType)
	}
	return false, nil
}

func fetchMesh(ctx context.Context, client *http.Client, base string) (Mesh, error) {
	apBody, err := doGet(ctx, client, base+"/?_type=vueData&_tag=vue_topo_data&Action=GetALLAP")
	if err != nil {
		return Mesh{}, err
	}
	if !looksLikeJSON(apBody) {
		return Mesh{}, errSessionExpired
	}
	units, err := parseUnits(apBody)
	if err != nil {
		return Mesh{}, err
	}

	clientBody, err := doGet(ctx, client, base+"/?_type=vueData&_tag=vue_topo_data&Action=GetALLClients")
	if err != nil {
		return Mesh{}, err
	}
	if !looksLikeJSON(clientBody) {
		return Mesh{}, errSessionExpired
	}
	stations, err := parseStations(clientBody)
	if err != nil {
		return Mesh{}, err
	}

	return Mesh{Units: units, Stations: stations}, nil
}

func doGet(ctx context.Context, client *http.Client, target string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("zte: http status " + strconv.Itoa(resp.StatusCode))
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
}

func looksLikeJSON(b []byte) bool {
	s := strings.TrimSpace(string(b))
	return strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")
}

func parseUnits(body []byte) ([]Unit, error) {
	var raw struct {
		APData map[string]json.RawMessage `json:"apData"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	if len(raw.APData) == 0 {
		return nil, errSessionExpired
	}
	type rawUnit struct {
		InstID       string `json:"instID"`
		Role         string `json:"role"`
		DeviceName   string `json:"DeviceName"`
		ModelName    string `json:"ModelName"`
		MacAddr      string `json:"MacAddr"`
		IpAddr       string `json:"IpAddr"`
		InstIDParent string `json:"instID_Parent"`
		AccessType   string `json:"AccessType"`
		LinkSpeed    string `json:"LinkSpeed"`
		Channel0     string `json:"Channel0"`
		Channel1     string `json:"Channel1"`
		MeshStatus   string `json:"MeshStatus"`
	}
	units := make([]Unit, 0, len(raw.APData))
	for k, v := range raw.APData {
		if k == "MGET_INST_NUM" {
			continue
		}
		var u rawUnit
		if err := json.Unmarshal(v, &u); err != nil || u.InstID == "" {
			continue
		}
		units = append(units, Unit{
			InstID:        strings.TrimSpace(u.InstID),
			Role:          strings.ToLower(strings.TrimSpace(u.Role)),
			Name:          strings.TrimSpace(u.DeviceName),
			Model:         strings.TrimSpace(u.ModelName),
			MAC:           strings.ToUpper(strings.TrimSpace(u.MacAddr)),
			IP:            strings.TrimSpace(u.IpAddr),
			ParentID:      strings.TrimSpace(u.InstIDParent),
			AccessType:    strings.TrimSpace(u.AccessType),
			LinkSpeedMbps: parseInt(u.LinkSpeed),
			Channel24g:    parseInt(u.Channel0),
			Channel5g:     parseInt(u.Channel1),
			Online:        u.MeshStatus == "" || u.MeshStatus == "1",
		})
	}
	return units, nil
}

func parseStations(body []byte) ([]Station, error) {
	var raw struct {
		ClientsData map[string]json.RawMessage `json:"clientsData"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	type rawClient struct {
		MacAddr      string `json:"MacAddr"`
		IpAddr       string `json:"IpAddr"`
		HostName     string `json:"HostName"`
		Parent       string `json:"parent"`
		Essid        string `json:"Essid"`
		AccessType   string `json:"AccessType"`
		Channel      string `json:"Channel"`
		Rssi         string `json:"Rssi"`
		SNR          string `json:"SNR"`
		LinkSpeed    string `json:"LinkSpeed"`
		AssocTime    string `json:"AssocTime"`
		RxRateBps    string `json:"RxRateBps"`
		TxRateBps    string `json:"TxRateBps"`
		RxRateKbps   string `json:"RxRateKbps"`
		TxRateKbps   string `json:"TxRateKbps"`
		RxRateMbps   string `json:"RxRateMbps"`
		TxRateMbps   string `json:"TxRateMbps"`
		WirelessMode string `json:"WirelessMode"`
	}
	stations := make([]Station, 0, len(raw.ClientsData))
	for k, v := range raw.ClientsData {
		if k == "MGET_INST_NUM" {
			continue
		}
		var c rawClient
		if err := json.Unmarshal(v, &c); err != nil {
			continue
		}
		mac := strings.ToUpper(strings.TrimSpace(c.MacAddr))
		if mac == "" {
			continue
		}
		ch := parseInt(c.Channel)
		band := classifyBand(c.AccessType, c.Essid, ch)
		ip := strings.TrimSpace(c.IpAddr)
		if ip == "0.0.0.0" {
			ip = ""
		}
		stations = append(stations, Station{
			MAC:           mac,
			IP:            ip,
			Name:          strings.TrimSpace(c.HostName),
			ParentID:      strings.TrimSpace(c.Parent),
			SSID:          strings.TrimSpace(c.Essid),
			Band:          band,
			Channel:       ch,
			RSSI:          parseInt(c.Rssi),
			SNR:           parseInt(c.SNR),
			LinkSpeedMbps: parseInt(c.LinkSpeed),
			AssocTimeSec:  parseInt64(c.AssocTime),
			RxMbps:        rateToMbps(c.RxRateBps, c.RxRateKbps, c.RxRateMbps),
			TxMbps:        rateToMbps(c.TxRateBps, c.TxRateKbps, c.TxRateMbps),
			WirelessMode:  strings.TrimSpace(c.WirelessMode),
			Online:        true,
		})
	}
	return stations, nil
}

func classifyBand(accessType, essid string, channel int) string {
	if strings.Contains(strings.ToLower(strings.TrimSpace(essid)), "iot") {
		return "iot"
	}
	switch strings.TrimSpace(accessType) {
	case "1":
		return "2.4g"
	case "2":
		return "5g"
	case "0", "ETH":
		return "wired"
	}
	if channel > 14 {
		return "5g"
	}
	if channel > 0 {
		return "2.4g"
	}
	return "wired"
}

func rateToMbps(bps, kbps, mbps string) float64 {
	if v := parseFloat(bps); v > 0 {
		return v / 1_000_000
	}
	if v := parseFloat(mbps); v > 0 {
		return v
	}
	if v := parseFloat(kbps); v > 0 {
		return v / 1_000
	}
	return 0
}

func parseInt(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}

func parseInt64(s string) int64 {
	v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return v
}

func parseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v
}
