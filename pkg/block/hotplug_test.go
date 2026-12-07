package block

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	vergeos "github.com/verge-io/govergeos"
	"google.golang.org/grpc/codes"
)

// fakeDriveStatus serves the status record of the drives in fd.
type fakeDriveStatus struct {
	fd     *fakeDrives
	state  string
	age    time.Duration
	resets int
}

func (f *fakeDriveStatus) Get(_ context.Context, driveID int) (*DriveStatus, error) {
	return &DriveStatus{Key: driveID, Status: f.fd.get(driveID).PowerState, State: f.state, Modified: time.Now().Add(-f.age).Unix()}, nil
}

func (f *fakeDriveStatus) Reset(_ context.Context, statusKey int) error {
	f.fd.mu.Lock()
	defer f.fd.mu.Unlock()
	f.resets++
	f.fd.drives[statusKey].PowerState = driveOffline
	return nil
}

func TestStuckHotplug(t *testing.T) {
	tests := []struct {
		name       string
		call       func(*BlockController, string, string) error
		machine    int
		state      string // status record state
		age        time.Duration
		hotplugErr error

		wantCode     codes.Code
		wantMsg      string
		wantResets   int
		wantHotplugs int
		wantMachine  int
		wantPower    string
	}{
		{name: "publish resets a stuck drive and hotplugs it", call: publish, machine: nodeAMach, state: driveOffline, age: 5 * time.Minute,
			wantResets: 1, wantHotplugs: 1, wantMachine: nodeAMach, wantPower: driveOnline},
		{name: "publish resets a stuck drive parked on the pool", call: publish, machine: poolMachine, state: driveOffline, age: 5 * time.Minute,
			wantResets: 1, wantHotplugs: 1, wantMachine: nodeAMach, wantPower: driveOnline},
		{name: "publish names the remedy when the hotplug fails again", call: publish, machine: nodeAMach, state: driveOffline, age: 5 * time.Minute,
			hotplugErr: errors.New("timeout"),
			wantCode:   codes.FailedPrecondition, wantMsg: "Live-migrate or power-cycle", wantResets: 1, wantHotplugs: 1, wantMachine: nodeAMach, wantPower: driveOffline},
		{name: "publish waits for a hotplug in flight", call: publish, machine: nodeAMach, state: driveOffline, age: time.Second,
			wantCode: codes.Unavailable, wantMachine: nodeAMach, wantPower: driveHotplug},
		{name: "unpublish resets a stuck drive and moves it to the pool", call: unpublish, machine: nodeAMach, state: driveOffline, age: 5 * time.Minute,
			wantResets: 1, wantMachine: poolMachine, wantPower: driveOffline},
		{name: "unpublish waits for a hotplug in flight", call: unpublish, machine: nodeAMach, state: driveOffline, age: time.Second,
			wantCode: codes.Unavailable, wantMachine: nodeAMach, wantPower: driveHotplug},
		{name: "unpublish leaves a drive stuck while unplugging", call: unpublish, machine: nodeAMach, state: driveOnline, age: 5 * time.Minute,
			wantCode: codes.FailedPrecondition, wantMsg: "may still have the device", wantMachine: nodeAMach, wantPower: driveHotplug},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, fd, _ := safetyController()
			st := &fakeDriveStatus{fd: fd, state: tt.state, age: tt.age}
			c.driveStatus = st
			fd.add(vergeos.VMDrive{ID: 100, Name: "csi-pvc", Machine: tt.machine, PowerState: driveHotplug})
			fd.hotplugErr = tt.hotplugErr

			err := tt.call(c, "100", "name:node-a")
			wantCode(t, err, tt.wantCode)
			if tt.wantMsg != "" && !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not contain %q", err, tt.wantMsg)
			}
			if st.resets != tt.wantResets || fd.hotplugs != tt.wantHotplugs || fd.unplugs != 0 {
				t.Errorf("resets=%d hotplugs=%d unplugs=%d, want %d, %d, 0", st.resets, fd.hotplugs, fd.unplugs, tt.wantResets, tt.wantHotplugs)
			}
			if got := fd.get(100); got.Machine != tt.wantMachine || got.PowerState != tt.wantPower {
				t.Errorf("drive machine=%d power=%q, want %d, %q", got.Machine, got.PowerState, tt.wantMachine, tt.wantPower)
			}
		})
	}
}

func TestDriveStatusAPI(t *testing.T) {
	var put string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, `{"err":"no auth"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/machine_drive_status" && r.URL.Query().Get("filter") == "parent_drive eq 69":
			json.NewEncoder(w).Encode([]map[string]any{{"$key": 7, "status": "hotplug", "state": "offline", "modified": 1796670161}})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v4/machine_drive_status/7":
			b, _ := io.ReadAll(r.Body)
			put = string(b)
			w.Write([]byte("[]"))
		default:
			http.Error(w, `{"err":"unexpected request"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("VERGEOS_HOST", srv.URL+"/")
	t.Setenv("VERGEOS_API_KEY", "k")
	t.Setenv("VERGEOS_USERNAME", "")
	t.Setenv("VERGEOS_PASSWORD", "")
	a := newDriveStatusAPI()

	st, err := a.Get(context.Background(), 69)
	if err != nil {
		t.Fatal(err)
	}
	if want := (DriveStatus{Key: 7, Status: "hotplug", State: "offline", Modified: 1796670161}); *st != want {
		t.Errorf("status = %+v, want %+v", *st, want)
	}
	if err := a.Reset(context.Background(), st.Key); err != nil {
		t.Fatal(err)
	}
	if put != `{"state":"offline","status":"offline"}` {
		t.Errorf("reset body = %s", put)
	}
	if _, err := a.Get(context.Background(), 70); err == nil {
		t.Error("an API error must be returned")
	}
}
