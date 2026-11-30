package opennebula

import (
	"context"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/go-cty/cty/msgpack"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// SDKv2 CustomizeDiff cannot set computed fields inside a disk block.
type vmDiskPlanServer struct {
	tfprotov5.ProviderServer
	provider *schema.Provider
}

func ProviderServer() tfprotov5.ProviderServer {
	p := Provider()
	return vmDiskPlanServer{p.GRPCProvider(), p}
}

func vmDiskPlanArgument(disk cty.Value, field string) cty.Value {
	v := disk.GetAttr(field)
	if !v.IsNull() {
		return v
	}
	switch field {
	case "image_id":
		return cty.NumberIntVal(-1)
	case "size":
		return cty.NumberIntVal(0)
	default:
		return cty.StringVal("")
	}
}

func samePlannedDiskAttachment(old, planned cty.Value) bool {
	for _, field := range vmDiskAttachFields {
		if !vmDiskPlanArgument(old, field).RawEquals(vmDiskPlanArgument(planned, field)) {
			return false
		}
	}
	return true
}

func (s vmDiskPlanServer) PlanResourceChange(ctx context.Context, req *tfprotov5.PlanResourceChangeRequest) (*tfprotov5.PlanResourceChangeResponse, error) {
	resp, err := s.ProviderServer.PlanResourceChange(ctx, req)
	if err != nil || resp.PlannedState == nil || resp.PlannedState == req.PriorState {
		return resp, err
	}
	switch req.TypeName {
	case "opennebula_virtual_machine", "opennebula_virtual_router_instance":
	default:
		return resp, nil
	}

	ty := s.provider.ResourcesMap[req.TypeName].CoreConfigSchema().ImpliedType()
	prior, err := msgpack.Unmarshal(req.PriorState.MsgPack, ty)
	if err != nil {
		return nil, err
	}
	plan, err := msgpack.Unmarshal(resp.PlannedState.MsgPack, ty)
	if err != nil {
		return nil, err
	}
	if prior.IsNull() || plan.IsNull() {
		return resp, nil
	}

	disks := plan.GetAttr("disk")
	if !disks.IsKnown() || disks.IsNull() || disks.LengthInt() == 0 {
		return resp, nil
	}
	oldByLabel := make(map[string]cty.Value)
	oldDisks := prior.GetAttr("disk")
	if !oldDisks.IsNull() {
		for _, disk := range oldDisks.AsValueSlice() {
			label := disk.GetAttr("disk_label")
			if !label.IsNull() {
				oldByLabel[label.AsString()] = disk
			}
		}
	}

	items := disks.AsValueSlice()
	computed := diskComputedVMFields()
	for i, disk := range items {
		if !disk.IsKnown() || disk.IsNull() {
			continue
		}
		label := disk.GetAttr("disk_label")
		var old cty.Value
		if label.IsKnown() && !label.IsNull() {
			old = oldByLabel[label.AsString()]
		}
		retained := old != cty.NilVal && len(resp.RequiresReplace) == 0 && samePlannedDiskAttachment(old, disk)
		sameSize := retained && vmDiskPlanArgument(old, "size").RawEquals(vmDiskPlanArgument(disk, "size"))
		fields := disk.AsValueMap()
		for key := range computed {
			if retained && (key != "computed_size" || sameSize) {
				fields[key] = old.GetAttr(key)
			} else {
				fields[key] = cty.UnknownVal(fields[key].Type())
			}
		}
		items[i] = cty.ObjectVal(fields)
	}
	fields := plan.AsValueMap()
	fields["disk"] = cty.ListVal(items)
	encoded, err := msgpack.Marshal(cty.ObjectVal(fields), ty)
	if err != nil {
		return nil, err
	}
	resp.PlannedState = &tfprotov5.DynamicValue{MsgPack: encoded}
	return resp, nil
}
