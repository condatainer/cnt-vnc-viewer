package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/condatainer/cnt-vnc-viewer/pkg/config"
)

func TestGenerateEphemeralCert(t *testing.T) {
	certPEM, keyPEM, err := GenerateEphemeralCert()
	if err != nil {
		t.Fatalf("GenerateEphemeralCert failed: %v", err)
	}

	if len(certPEM) == 0 || len(keyPEM) == 0 {
		t.Fatalf("empty cert or key PEM generated")
	}
}

func TestSessionHandler(t *testing.T) {
	os.Setenv("SLURM_JOB_ID", "1234567")
	os.Setenv("JOB_WALLTIME_REMAINING", "3600")
	defer os.Unsetenv("SLURM_JOB_ID")
	defer os.Unsetenv("JOB_WALLTIME_REMAINING")

	cfg := &config.Config{
		VNCAddr:     "127.0.0.1:5901",
		EnableAudio: true,
	}

	h := NewSessionHandler(cfg, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", w.Code)
	}

	var info SessionInfo
	if err := json.NewDecoder(w.Body).Decode(&info); err != nil {
		t.Fatalf("failed to decode json response: %v", err)
	}

	if info.JobID != "1234567" {
		t.Errorf("expected JobID 1234567, got %s", info.JobID)
	}
	if info.JobScheduler != "Slurm" {
		t.Errorf("expected JobScheduler Slurm, got %s", info.JobScheduler)
	}
	if info.WalltimeRemainingSec != 3600 {
		t.Errorf("expected WalltimeRemainingSec 3600, got %d", info.WalltimeRemainingSec)
	}
	if info.VNCTarget != "127.0.0.1:5901" {
		t.Errorf("expected VNCTarget 127.0.0.1:5901, got %s", info.VNCTarget)
	}
}

func TestServerListenHTTPUnixSocket(t *testing.T) {
	tmpDir := t.TempDir()
	sockPath := filepath.Join(tmpDir, "nested", "http.sock")

	// Pre-create a stale file to verify listen() removes it cleanly.
	if err := os.MkdirAll(filepath.Dir(sockPath), 0700); err != nil {
		t.Fatalf("failed to create parent dir: %v", err)
	}
	if err := os.WriteFile(sockPath, []byte("stale"), 0644); err != nil {
		t.Fatalf("failed to create stale file: %v", err)
	}

	cfg := &config.Config{
		ListenHTTP: "unix:" + sockPath,
		VNCAddr:    "unix:" + filepath.Join(tmpDir, "vnc.sock"),
	}
	srv := NewServer(cfg, nil, nil, nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	// Verify 0600 permissions.
	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("expected socket file at %s: %v", sockPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("expected socket mode 0600, got %04o", mode)
	}

	// Verify /api/health responds over the Unix socket.
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
		Timeout: 2 * time.Second,
	}
	resp, err := client.Get("http://localhost/api/health")
	if err != nil {
		t.Fatalf("GET /api/health over unix socket failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	// Verify Stop() removes the socket file.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Stop(ctx); err != nil {
		t.Fatalf("Stop() failed: %v", err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("expected socket file %s to be removed after Stop(), got err=%v", sockPath, err)
	}
}

