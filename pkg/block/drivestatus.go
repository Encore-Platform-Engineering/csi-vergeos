package block

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// driveStatusAPI is the DriveStatusClient for a real VergeOS system. It calls
// the API directly because govergeos has no machine_drive_status service.
type driveStatusAPI struct {
	baseURL string
	http    *http.Client
	auth    func(*http.Request)
}

// newDriveStatusAPI reads the same VERGEOS_* environment variables as
// vergeos.WithEnvConfig.
func newDriveStatusAPI() *driveStatusAPI {
	a := &driveStatusAPI{
		baseURL: strings.TrimSuffix(os.Getenv("VERGEOS_HOST"), "/") + "/api/v4",
		http:    &http.Client{Timeout: 30 * time.Second},
	}
	if v := os.Getenv("VERGEOS_VERIFY_SSL"); strings.EqualFold(v, "false") || v == "0" {
		a.http.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	user, pass, key := os.Getenv("VERGEOS_USERNAME"), os.Getenv("VERGEOS_PASSWORD"), os.Getenv("VERGEOS_API_KEY")
	if user != "" && pass != "" {
		a.auth = func(r *http.Request) { r.SetBasicAuth(user, pass) }
	} else {
		a.auth = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
	}
	return a
}

func (a *driveStatusAPI) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, rd)
	if err != nil {
		return err
	}
	a.auth(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("vergeos: %s %s: HTTP %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(data))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (a *driveStatusAPI) Get(ctx context.Context, driveID int) (*DriveStatus, error) {
	q := url.Values{
		"filter": {fmt.Sprintf("parent_drive eq %d", driveID)},
		"fields": {"$key,status,state,modified"},
	}
	var rows []DriveStatus
	if err := a.do(ctx, http.MethodGet, "/machine_drive_status?"+q.Encode(), nil, &rows); err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("vergeos: %d status records for drive %d, want 1", len(rows), driveID)
	}
	return &rows[0], nil
}

func (a *driveStatusAPI) Reset(ctx context.Context, statusKey int) error {
	return a.do(ctx, http.MethodPut, fmt.Sprintf("/machine_drive_status/%d", statusKey),
		map[string]string{"status": driveOffline, "state": driveOffline}, nil)
}
