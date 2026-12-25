package services

import (
	"512SvMan/db"
	"512SvMan/protocol"
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	grpcProtocol "github.com/Maruqes/512SvMan/api/proto/protocol"
	grpcVirsh "github.com/Maruqes/512SvMan/api/proto/virsh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type dedicateSocketFixture struct {
	grpcVirsh.UnimplementedSlaveVirshServiceServer
	dedicateErr error
	request     *grpcVirsh.DedicateSocketRequest
	pinning     *grpcVirsh.CPUPinningResponse
	pinningErr  error
	migrated    chan struct{}
}

func (f *dedicateSocketFixture) GetVmByName(context.Context, *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.Vm, error) {
	return &grpcVirsh.Vm{Name: "guest", MachineName: "origin"}, nil
}

func (f *dedicateSocketFixture) DedicateSocket(_ context.Context, req *grpcVirsh.DedicateSocketRequest) (*grpcVirsh.OkResponse, error) {
	f.request = req
	if f.dedicateErr != nil {
		return nil, f.dedicateErr
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (f *dedicateSocketFixture) GetCPUPinning(context.Context, *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.CPUPinningResponse, error) {
	return f.pinning, f.pinningErr
}

func (f *dedicateSocketFixture) MigrateVM(context.Context, *grpcVirsh.MigrateVmRequest) (*grpcVirsh.OkResponse, error) {
	f.migrated <- struct{}{}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func TestDedicateSocketAndMigrationRefusal(t *testing.T) {
	// Isolate the global slave registry from other service tests.
	if os.Getenv("HYPERHIVE_DEDICATE_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestDedicateSocketAndMigrationRefusal$", "-test.count=1")
		cmd.Env = append(os.Environ(), "HYPERHIVE_DEDICATE_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated fixture: %v\n%s", err, out)
		}
		return
	}
	fixture := &dedicateSocketFixture{migrated: make(chan struct{}, 1)}
	for addr, machine := range map[string]string{"127.0.0.3": "origin", "127.0.0.4": "destination"} {
		listener, err := net.Listen("tcp", addr+":50052")
		if err != nil {
			t.Fatal(err)
		}
		rpc := grpc.NewServer()
		if machine == "origin" {
			grpcVirsh.RegisterSlaveVirshServiceServer(rpc, fixture)
		}
		grpcProtocol.RegisterClientServiceServer(rpc, dnsDeletionPingFixture{})
		go rpc.Serve(listener)
		defer rpc.Stop()
		if err := protocol.NewSlaveConnection(addr, machine); err != nil {
			t.Fatal(err)
		}
		defer protocol.GetConnectionByMachineName(machine).Connection.Close()
	}
	var err error
	if db.DB, err = sql.Open("sqlite3", ":memory:"); err != nil {
		t.Fatal(err)
	}
	db.DB.SetMaxOpenConns(1)
	defer db.DB.Close()
	ctx := context.Background()
	if err := errors.Join(db.CreateVmLiveTable(ctx), db.AddVmLive(ctx, "guest")); err != nil {
		t.Fatal(err)
	}
	service := &VirshService{}

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, ""},
		{"slave reason", errors.New("socket 1 has no isolated cores"), "failed to dedicate socket 1 to VM guest: socket 1 has no isolated cores"},
		{"old slave", status.Error(codes.Unimplemented, "unknown method DedicateSocket"), "update the slave on origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.dedicateErr = tc.err
			err := service.DedicateSocket("guest", 1)
			if fixture.request.GetVmName() != "guest" || fixture.request.GetSocketId() != 1 {
				t.Fatalf("request = %v", fixture.request)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		pinning *grpcVirsh.CPUPinningResponse
		err     error
		want    string
	}{
		{"dedicated socket", &grpcVirsh.CPUPinningResponse{HasPinning: true, SocketDedicated: true}, nil, "remove its CPU pinning"},
		{"bound memory", &grpcVirsh.CPUPinningResponse{MemoryNodeset: "0"}, nil, "remove its CPU pinning"},
		{"unreadable pinning", nil, errors.New("libvirt down"), "failed to check CPU pinning"},
		{"plain pinning", &grpcVirsh.CPUPinningResponse{HasPinning: true}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.pinning, fixture.pinningErr = tc.pinning, tc.err
			err := service.MigrateVm(ctx, "origin", "destination", "guest", true, 10)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || len(fixture.migrated) != 0 {
					t.Fatalf("error = %v, want %q and no migration", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-fixture.migrated:
			case <-time.After(5 * time.Second):
				t.Fatal("migration was not started")
			}
		})
	}
}
