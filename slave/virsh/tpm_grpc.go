package virsh

import (
	"context"

	grpcVirsh "github.com/Maruqes/512SvMan/api/proto/virsh"
)

func (s *SlaveVirshService) GetTPM(ctx context.Context, req *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.TPMResponse, error) {
	enabled, model, err := GetTPM(req.Name)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.TPMResponse{VmName: req.Name, Enabled: enabled, Model: model}, nil
}

func (s *SlaveVirshService) SetTPM(ctx context.Context, req *grpcVirsh.SetTPMRequest) (*grpcVirsh.TPMResponse, error) {
	enabled, model, err := SetTPM(req.VmName, req.Enabled)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.TPMResponse{VmName: req.VmName, Enabled: enabled, Model: model}, nil
}
