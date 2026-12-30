package zte

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSourcePollSuccessAndReuse(t *testing.T) {
	const pass = "test-secret"
	const token = "70067608"
	expectedSum := sha256.Sum256([]byte(pass + token))
	expectedHash := hex.EncodeToString(expectedSum[:])

	loginCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := r.URL.Query().Get("_tag")
		action := r.URL.Query().Get("Action")
		switch tag {
		case "login_token_json":
			_, _ = w.Write([]byte(`{"_sessionToken":"sess1","logintoken":"` + token + `"}`))
		case "login_entry":
			loginCalls++
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.FormValue("Password") != expectedHash {
				_, _ = w.Write([]byte(`{"login_need_refresh":false,"loginErrType":"err"}`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "ok-cookie"})
			_, _ = w.Write([]byte(`{"login_need_refresh":true,"sess_token":"sess2","loginErrType":""}`))
		case "vue_topo_data":
			c, err := r.Cookie("SID")
			if err != nil || c.Value != "ok-cookie" {
				_, _ = w.Write([]byte(`<html>login</html>`))
				return
			}
			if action == "GetALLAP" {
				_, _ = w.Write([]byte(`{"apData":{"1":{"instID":"MESH.CONTROLLER","role":"controller","DeviceName":"BE7200","ModelName":"ZXSLC SR7410","MacAddr":"02:00:00:00:00:02","IpAddr":"192.0.2.2","AccessType":"Connecting","LinkSpeed":"0","Channel0":"1","Channel1":"153","MeshStatus":"1"},"2":{"instID":"MESH.AGENT1","role":"agent","DeviceName":"E2638","ModelName":"ZXHN E2638","MacAddr":"02:00:00:00:00:03","IpAddr":"192.0.2.3","instID_Parent":"MESH.CONTROLLER","AccessType":"ETH","LinkSpeed":"2500","Channel0":"3","Channel1":"153","MeshStatus":"1"},"MGET_INST_NUM":2}}`))
				return
			}
			if action == "GetALLClients" {
				_, _ = w.Write([]byte(`{"clientsData":{"1":{"Essid":"1601","parent":"MESH.AGENT1","Rssi":"-32","SNR":"65","HostName":"AppleTV","MacAddr":"02:00:00:00:00:24","LinkSpeed":"1201","AssocTime":"51371","AccessType":"2","IpAddr":"0.0.0.0","Channel":"153","RxRateBps":"1064000","TxRateBps":"512000","WirelessMode":"802.11ax"},"2":{"Essid":"1601-IOT","parent":"MESH.CONTROLLER","Rssi":"-39","SNR":"55","HostName":"Feeder","MacAddr":"02:00:00:00:00:25","LinkSpeed":"96","AssocTime":"52020","AccessType":"1","IpAddr":"192.0.2.25","Channel":"1","RxRateBps":"176","TxRateBps":"96","WirelessMode":"802.11n"}}}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	pwFile := filepath.Join(t.TempDir(), "zte.pass")
	if err := os.WriteFile(pwFile, []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var src Source
	src.baseURL = srv.URL
	now := time.Unix(1700000000, 0)

	mesh, st := src.Poll(context.Background(), "192.0.2.2", pwFile, now)
	if st != StateOK {
		t.Fatalf("first poll state = %v, want StateOK", st)
	}
	if len(mesh.Units) != 2 {
		t.Fatalf("units = %d, want 2", len(mesh.Units))
	}
	if len(mesh.Stations) != 2 {
		t.Fatalf("stations = %d, want 2", len(mesh.Stations))
	}
	byMAC := map[string]Station{}
	for _, st := range mesh.Stations {
		byMAC[st.MAC] = st
	}
	sta := byMAC["02:00:00:00:00:24"]
	if sta.MAC != "02:00:00:00:00:24" || sta.Band != "5g" || sta.RSSI != -32 || sta.SNR != 65 || sta.LinkSpeedMbps != 1201 || sta.ParentID != "MESH.AGENT1" {
		t.Fatalf("unexpected 5g station: %+v", sta)
	}
	iotSta := byMAC["02:00:00:00:00:25"]
	if iotSta.Band != "iot" || iotSta.SSID != "1601-IOT" {
		t.Fatalf("unexpected iot station: %+v", iotSta)
	}

	// Second poll reuses session without re-logging in.
	_, st = src.Poll(context.Background(), "192.0.2.2", pwFile, now.Add(15*time.Second))
	if st != StateOK {
		t.Fatalf("second poll state = %v, want StateOK", st)
	}
	if loginCalls != 1 {
		t.Fatalf("loginCalls = %d, want 1", loginCalls)
	}
}

func TestSourcePausesWhenSessionPreempted(t *testing.T) {
	pwFile := filepath.Join(t.TempDir(), "zte.pass")
	if err := os.WriteFile(pwFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	kicked := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := r.URL.Query().Get("_tag")
		switch tag {
		case "login_token_json":
			_, _ = w.Write([]byte(`{"_sessionToken":"s1","logintoken":"123"}`))
		case "login_entry":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "ok"})
			_, _ = w.Write([]byte(`{"login_need_refresh":true,"sess_token":"s2"}`))
		case "vue_topo_data":
			if kicked {
				_, _ = w.Write([]byte(`<html>redirect login</html>`))
				return
			}
			if r.URL.Query().Get("Action") == "GetALLAP" {
				_, _ = w.Write([]byte(`{"apData":{"1":{"instID":"MESH.CONTROLLER","role":"controller","MacAddr":"02:00:00:00:00:02","MeshStatus":"1"}}}`))
			} else {
				_, _ = w.Write([]byte(`{"clientsData":{}}`))
			}
		}
	}))
	defer srv.Close()

	var src Source
	src.baseURL = srv.URL
	now := time.Unix(1700000000, 0)

	if _, st := src.Poll(context.Background(), "192.0.2.2", pwFile, now); st != StateOK {
		t.Fatalf("initial poll = %v, want StateOK", st)
	}

	kicked = true
	if _, st := src.Poll(context.Background(), "192.0.2.2", pwFile, now.Add(30*time.Second)); st != StatePaused {
		t.Fatalf("preempted poll = %v, want StatePaused", st)
	}
}
