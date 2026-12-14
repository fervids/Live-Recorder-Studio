package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Single-instance handling: the lock is keyed to the data directory, so
// parallel instances on different data dirs (tests, the parity oracle)
// are unaffected. The running instance publishes its loopback port in
// instance.json; a second launch POSTs /api/ui/show to it (bringing its
// window forward) and exits.

type instanceInfo struct {
	Port int `json:"port"`
	PID  int `json:"pid"`
}

func instanceInfoPath(dataDir string) string {
	return filepath.Join(dataDir, "instance.json")
}

func writeInstanceInfo(dataDir string, port int) {
	info := instanceInfo{Port: port, PID: os.Getpid()}
	data, err := json.Marshal(info)
	if err != nil {
		return
	}
	tmp := instanceInfoPath(dataDir) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, instanceInfoPath(dataDir))
	}
}

func removeInstanceInfo(dataDir string) {
	// Only remove our own announcement (a relaunch may have replaced it).
	data, err := os.ReadFile(instanceInfoPath(dataDir))
	if err != nil {
		return
	}
	var info instanceInfo
	if json.Unmarshal(data, &info) == nil && info.PID == os.Getpid() {
		_ = os.Remove(instanceInfoPath(dataDir))
	}
}

func readInstancePort(dataDir string) int {
	data, err := os.ReadFile(instanceInfoPath(dataDir))
	if err != nil {
		return 0
	}
	var info instanceInfo
	if json.Unmarshal(data, &info) != nil {
		return 0
	}
	return info.Port
}

// signalExistingInstance asks the running instance to show its window.
// relaunched=true (post-update restart) instead waits briefly for the old
// process to release the lock; the caller retries acquire in that case.
func signalExistingInstance(dataDir string) {
	port := readInstancePort(dataDir)
	if port == 0 {
		log.Println("TikTok Live Recorder is already running.")
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/api/ui/show", port)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		log.Println("TikTok Live Recorder is already running.")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		log.Println("TikTok Live Recorder is already running; its window was brought forward.")
	} else {
		// Headless or not-yet-windowed instance: nothing to show.
		log.Println("TikTok Live Recorder is already running.")
	}
}
