package vmtemplates

import (
	"cmp"
	"errors"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
)

const (
	CloudInitDir = "/var/lib/libvirt/cloud-init"
	MinVMID      = 100
	MaxVMID      = 999999999
)

type ProvisionRequest struct {
	VMName       string           `json:"vmName"`
	VMID         int              `json:"vmID"`
	TemplateVMID int              `json:"templateVMID"`
	VCPUs        int              `json:"vcpus,omitempty"`
	RAMMiB       int              `json:"ramMiB,omitempty"`
	DiskGiB      int              `json:"diskGiB,omitempty"`
	CloudInit    CloudInitRequest `json:"cloudInit"`
}

func CompileProvision(t Template, req ProvisionRequest) (plugin.TaskSpec, error) {
	norm, err := ValidateTemplateInput(t)
	if err != nil {
		return plugin.TaskSpec{}, err
	}
	t = norm
	vmName := strings.TrimSpace(req.VMName)
	if vmName == "" || len(vmName) > 63 || !hostnameRe.MatchString(vmName) {
		return plugin.TaskSpec{}, invalid("vmName must be 1-63 lowercase DNS label characters")
	}
	vcpus, ram, disk := cmp.Or(req.VCPUs, t.DefaultVCPUs), cmp.Or(req.RAMMiB, t.DefaultRAMMiB), cmp.Or(req.DiskGiB, t.DefaultDiskGiB)
	if vcpus < MinVCPUs || vcpus > MaxVCPUs || ram < MinRAMMiB || ram > MaxRAMMiB || disk < MinDiskGiB || disk > MaxDiskGiB {
		return plugin.TaskSpec{}, invalid("vcpus, ramMiB, and diskGiB must be within supported bounds")
	}
	if t.Hypervisor == HypervisorProxmox {
		return compileProxmox(t, req, vmName, vcpus, ram)
	}
	return compileLibvirt(t, req, vmName, vcpus, ram, disk)
}
func commandStep(name string, argv []string) plugin.TaskStep {
	return plugin.TaskStep{Name: name, Module: "ansible.builtin.command", Params: map[string]any{"argv": argv}}
}
func copyStep(name, dest, content string) plugin.TaskStep {
	return plugin.TaskStep{Name: name, Module: "ansible.builtin.copy", Params: map[string]any{"content": content, "dest": dest, "owner": "root", "group": "root", "mode": "0600"}}
}
func validateCloudInitArtifacts(userData, networkConfig string) error {
	if !strings.HasPrefix(userData, "#cloud-config\n") || strings.IndexByte(userData, 0) >= 0 || strings.TrimSpace(networkConfig) == "" || strings.IndexByte(networkConfig, 0) >= 0 {
		return invalid("cloud-init artifacts must be valid #cloud-config user-data and non-empty network-config")
	}
	return nil
}
func compileLibvirt(t Template, req ProvisionRequest, vmName string, vcpus, ram, disk int) (plugin.TaskSpec, error) {
	ciReq := req.CloudInit
	if strings.TrimSpace(ciReq.Username) == "" {
		ciReq.Username = t.DefaultUser
	}
	ci, err := RenderCloudInit(ciReq)
	if err := errors.Join(err, validateCloudInitArtifacts(ci.UserData, ci.NetworkConfig)); err != nil {
		return plugin.TaskSpec{}, err
	}
	dir := CloudInitDir + "/" + vmName
	userDataPath, networkConfigPath := dir+"/user-data", dir+"/network-config"
	argv := []string{
		"virt-install", "--connect", "qemu:///system", "--name", vmName,
		"--memory", strconv.Itoa(ram), "--vcpus", strconv.Itoa(vcpus),
		"--disk", "path=" + t.ImageRef + ",format=qcow2,size=" + strconv.Itoa(disk),
		"--cloud-init", "user-data=" + userDataPath + ",network-config=" + networkConfigPath,
		"--import", "--noautoconsole",
	}
	return plugin.TaskSpec{
		Name: "Provision libvirt VM " + vmName + " from template " + t.Name,
		Steps: []plugin.TaskStep{
			{Name: "Create cloud-init seed directory", Module: "ansible.builtin.file", Params: map[string]any{"path": dir, "state": "directory", "owner": "root", "group": "root", "mode": "0700"}},
			copyStep("Write cloud-init user-data", userDataPath, ci.UserData),
			copyStep("Write cloud-init network-config", networkConfigPath, ci.NetworkConfig),
			commandStep("Provision VM with virt-install", argv),
		},
	}, nil
}
func compileProxmox(t Template, req ProvisionRequest, vmName string, vcpus, ram int) (plugin.TaskSpec, error) {
	if req.VMID < MinVMID || req.VMID > MaxVMID || req.TemplateVMID < MinVMID || req.TemplateVMID > MaxVMID || req.VMID == req.TemplateVMID {
		return plugin.TaskSpec{}, invalid("vmID and templateVMID must be distinct values between %d and %d", MinVMID, MaxVMID)
	}
	cloneArgv := []string{"qm", "clone", strconv.Itoa(req.TemplateVMID), strconv.Itoa(req.VMID), "--name", vmName, "--full"}
	setArgv := []string{"qm", "set", strconv.Itoa(req.VMID), "--cores", strconv.Itoa(vcpus), "--memory", strconv.Itoa(ram), "--ciuser", t.DefaultUser}
	return plugin.TaskSpec{
		Name: "Provision proxmox VM " + vmName + " from template " + t.Name,
		Steps: []plugin.TaskStep{
			commandStep("Clone VM template with qm clone", cloneArgv),
			commandStep("Configure VM with qm set", setArgv),
		},
	}, nil
}
