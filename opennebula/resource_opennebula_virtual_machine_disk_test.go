package opennebula

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/OpenNebula/one/src/oca/go/src/goca/schemas/vm"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

const diskVMAddress = "opennebula_virtual_machine.test"

var diskProviderFactories = map[string]func() (tfprotov5.ProviderServer, error){
	"opennebula": func() (tfprotov5.ProviderServer, error) {
		return vmDiskPlanServer{testAccProvider.GRPCProvider(), testAccProvider}, nil
	},
}

func TestAccVirtualMachineDiskUpdate(t *testing.T) {
	const name = "test-vm-disk-update"
	const images = `
resource "opennebula_image" "persistent" {
  name         = "test-vm-disk-persistent"
  type         = "DATABLOCK"
  size         = 8
  datastore_id = 1
  persistent   = true
}
resource "opennebula_image" "clone" {
  name         = "test-vm-disk-clone"
  type         = "DATABLOCK"
  size         = 8
  datastore_id = 1
}
`
	data := func(image string, size int) string {
		return fmt.Sprintf(`disk {
  disk_label = "data"
  image_id   = opennebula_image.%s.id
  size       = %d
}`, image, size)
	}
	config := func(disks ...string) string { return images + testDiskVM(name, disks...) }
	swap := testSwapDisk("swap")
	small, grown := data("persistent", 8), data("persistent", 16)
	const preventReplacement = `on_disk_change = "RECREATE"
  lifecycle { prevent_destroy = true }`

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV5ProviderFactories: diskProviderFactories,
		CheckDestroy:             testAccCheckVirtualMachineDestroy,
		Steps: []resource.TestStep{
			{Config: testDiskVM(name), Check: testAccSetDSdummy()},
			{Config: testDiskVM(name, swap), Check: testAccPrepareDiskDetach},
			{Config: config(preventReplacement, small), PlanOnly: true, ExpectError: regexp.MustCompile("cannot be destroyed")},
			{Config: config(small), Check: resource.TestCheckResourceAttr(diskVMAddress, "disk.0.computed_size", "8")},
			{Config: config(grown), Check: resource.TestCheckResourceAttr(diskVMAddress, "disk.0.computed_size", "16")},
			// The swap attaches before the shrink fails. Both disks should now match the next plan.
			{Config: config(small, swap), ExpectError: regexp.MustCompile("cannot shrink")},
			{Config: config(grown, swap), PlanOnly: true},
			{Config: config(data("clone", 32), swap), Check: resource.TestCheckResourceAttr(diskVMAddress, "disk.0.computed_size", "32")},
			{Config: config(), Check: resource.TestCheckResourceAttr(diskVMAddress, "disk.#", "0")},
		},
	})
}

func TestAccVirtualMachineDuplicateDisks(t *testing.T) {
	const name = "test-vm-duplicate-disks"
	const output = `
output "disk_ids" { value = join(",", opennebula_virtual_machine.test.disk[*].disk_id) }
`
	first, second := testSwapDisk("first"), testSwapDisk("second")
	var reversedIDs string
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV5ProviderFactories: diskProviderFactories,
		CheckDestroy:             testAccCheckVirtualMachineDestroy,
		Steps: []resource.TestStep{
			{Config: testDiskVM(name, first, second)},
			{
				ResourceName: diskVMAddress,
				ImportState:  true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("import returned %d resources", len(states))
					}
					disks := states[0].Attributes
					if disks["disk.0.disk_label"] != "first" || disks["disk.1.disk_label"] != "second" {
						return fmt.Errorf("expected imported disks first and second")
					}
					firstID, secondID := disks["disk.0.disk_id"], disks["disk.1.disk_id"]
					if firstID == "" || secondID == "" || firstID == secondID {
						return fmt.Errorf("expected two distinct disk IDs, got %q and %q", firstID, secondID)
					}
					reversedIDs = secondID + "," + firstID
					return nil
				},
			},
			{Config: testDiskVM(name, first, first), PlanOnly: true, ExpectError: regexp.MustCompile("duplicate disk label")},
			{Config: testDiskVM(name, testSwapDisk(" first")), PlanOnly: true, ExpectError: regexp.MustCompile("whitespace")},
			{
				Config: testDiskVM(name, second, first) + output,
				Check: func(s *terraform.State) error {
					return resource.TestCheckOutput("disk_ids", reversedIDs)(s)
				},
			},
		},
	})
}

func testDiskVM(name string, disks ...string) string {
	return fmt.Sprintf(`
resource "opennebula_virtual_machine" "test" {
  name          = %q
  cpu           = 0.1
  memory        = 128
  hard_shutdown = true
  %s
}
`, name, strings.Join(disks, "\n"))
}

func testSwapDisk(label string) string {
	return fmt.Sprintf(`disk {
  disk_label    = %q
  volatile_type = "swap"
  size          = 16
}`, label)
}

func testAccPrepareDiskDetach(s *terraform.State) error {
	id, err := strconv.Atoi(s.RootModule().Resources[diskVMAddress].Primary.ID)
	if err != nil {
		return err
	}
	vmc := testAccProvider.Meta().(*Configuration).Controller.VM(id)
	info, err := vmc.Info(false)
	if err != nil {
		return err
	}
	// A VM without a guest must be powered off for KVM to detach its disk.
	if history := info.HistoryRecords; len(history) > 0 && history[len(history)-1].VMMad == "dummy" {
		return nil
	}
	if err := vmc.PoweroffHard(); err != nil {
		return err
	}
	return waitForVMState(id, vm.Poweroff, defaultVMTimeout)
}
