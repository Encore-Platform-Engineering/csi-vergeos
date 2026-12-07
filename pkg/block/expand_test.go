package block

import (
	"context"
	"errors"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	vergeos "github.com/verge-io/govergeos"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const gib int64 = 1 << 30

func TestBlockControllerExpandVolume(t *testing.T) {
	tests := []struct {
		name            string
		volumeID        string
		driveName       string
		required, limit int64
		volCap          *csi.VolumeCapability
		updateErr       error

		wantCode    codes.Code
		wantSize    int64 // response capacity and final drive size
		wantUpdates int
		wantNode    bool
	}{
		{name: "grows", volumeID: "100", required: 2 * gib, volCap: fsCap("ext4"), wantSize: 2 * gib, wantUpdates: 1, wantNode: true},
		{name: "no capability means node expansion", volumeID: "100", required: 2 * gib, wantSize: 2 * gib, wantUpdates: 1, wantNode: true},
		{name: "raw block needs no node expansion", volumeID: "100", required: 2 * gib, volCap: rawBlockCap(), wantSize: 2 * gib, wantUpdates: 1},
		{name: "size already reached", volumeID: "100", required: gib, volCap: fsCap("ext4"), wantSize: gib, wantNode: true},
		{name: "smaller request keeps the size", volumeID: "100", required: gib / 2, volCap: fsCap("ext4"), wantSize: gib, wantNode: true},
		{name: "limit below current size", volumeID: "100", required: gib / 4, limit: gib / 2, wantCode: codes.OutOfRange, wantSize: gib},
		{name: "required above limit", volumeID: "100", required: 3 * gib, limit: 2 * gib, wantCode: codes.OutOfRange, wantSize: gib},
		{name: "no capacity range", volumeID: "100", wantCode: codes.InvalidArgument, wantSize: gib},
		{name: "no volume ID", required: 2 * gib, wantCode: codes.InvalidArgument, wantSize: gib},
		{name: "unknown drive", volumeID: "999", required: 2 * gib, wantCode: codes.NotFound, wantSize: gib},
		{name: "not our drive", volumeID: "100", driveName: "boot-disk", required: 2 * gib, wantCode: codes.NotFound, wantSize: gib},
		{name: "VergeOS error", volumeID: "100", required: 2 * gib, updateErr: errors.New("boom"), wantCode: codes.Unavailable, wantSize: gib, wantUpdates: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, drives := newTestBlockController()
			name := "csi-test-pvc"
			if tt.driveName != "" {
				name = tt.driveName
			}
			drives.drives[100] = &vergeos.VMDrive{ID: 100, Name: name, SizeBytes: gib, Machine: 500, PowerState: "online"}
			updates := 0
			drives.updateFn = func(_ context.Context, id int, req *vergeos.VMDriveUpdateRequest) (*vergeos.VMDrive, error) {
				updates++
				if tt.updateErr != nil {
					return nil, tt.updateErr
				}
				drives.drives[id].SizeBytes = *req.SizeBytes
				return drives.drives[id], nil
			}

			req := &csi.ControllerExpandVolumeRequest{VolumeId: tt.volumeID, VolumeCapability: tt.volCap}
			if tt.required != 0 || tt.limit != 0 {
				req.CapacityRange = &csi.CapacityRange{RequiredBytes: tt.required, LimitBytes: tt.limit}
			}
			resp, err := c.ControllerExpandVolume(context.Background(), req)

			if got := status.Code(err); got != tt.wantCode {
				t.Fatalf("code = %v (%v), want %v", got, err, tt.wantCode)
			}
			if updates != tt.wantUpdates {
				t.Errorf("updates = %d, want %d", updates, tt.wantUpdates)
			}
			if got := drives.drives[100].SizeBytes; got != tt.wantSize {
				t.Errorf("drive size = %d, want %d", got, tt.wantSize)
			}
			if err != nil {
				return
			}
			if resp.CapacityBytes != tt.wantSize {
				t.Errorf("CapacityBytes = %d, want %d", resp.CapacityBytes, tt.wantSize)
			}
			if resp.NodeExpansionRequired != tt.wantNode {
				t.Errorf("NodeExpansionRequired = %v, want %v", resp.NodeExpansionRequired, tt.wantNode)
			}
		})
	}
}

func TestBlockNodeExpandVolume(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name        string
		volumeID    string
		path        string
		volCap      *csi.VolumeCapability
		resizeErr   error
		wantCode    codes.Code
		wantResizes int
	}{
		{name: "filesystem", volumeID: "100", path: dir, volCap: fsCap("ext4"), wantResizes: 1},
		{name: "filesystem without capability", volumeID: "100", path: dir, wantResizes: 1},
		{name: "raw block capability", volumeID: "100", path: dir, volCap: rawBlockCap()},
		{name: "device node without capability", volumeID: "100", path: "/dev/null"},
		{name: "resize fails", volumeID: "100", path: dir, resizeErr: errors.New("boom"), wantCode: codes.Internal, wantResizes: 1},
		{name: "missing path", volumeID: "100", path: dir + "/gone", wantCode: codes.NotFound},
		{name: "no path", volumeID: "100", wantCode: codes.InvalidArgument},
		{name: "no volume ID", path: dir, wantCode: codes.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node, mounter, _ := newTestBlockNode()
			mounter.resizeErr = tt.resizeErr
			_, err := node.NodeExpandVolume(context.Background(), &csi.NodeExpandVolumeRequest{
				VolumeId: tt.volumeID, VolumePath: tt.path, VolumeCapability: tt.volCap,
			})
			if got := status.Code(err); got != tt.wantCode {
				t.Fatalf("code = %v (%v), want %v", got, err, tt.wantCode)
			}
			if len(mounter.resizeCalls) != tt.wantResizes {
				t.Errorf("resize calls = %v, want %d", mounter.resizeCalls, tt.wantResizes)
			}
		})
	}
}
