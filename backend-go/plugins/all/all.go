package all

import (
	// Connection plugins
	_ "air-traffic-control/backend/plugins/connection/agent"
	_ "air-traffic-control/backend/plugins/connection/cloudflaremesh"
	_ "air-traffic-control/backend/plugins/connection/local"
	_ "air-traffic-control/backend/plugins/connection/snmp"
	_ "air-traffic-control/backend/plugins/connection/ssh"
	_ "air-traffic-control/backend/plugins/connection/tailscale"
	_ "air-traffic-control/backend/plugins/connection/winrm"

	// Elevation plugins
	_ "air-traffic-control/backend/plugins/elevation/doas"
	_ "air-traffic-control/backend/plugins/elevation/none"
	_ "air-traffic-control/backend/plugins/elevation/run0"
	_ "air-traffic-control/backend/plugins/elevation/sudo"

	// Package manager plugins
	_ "air-traffic-control/backend/plugins/package/apk"
	_ "air-traffic-control/backend/plugins/package/apt"
	_ "air-traffic-control/backend/plugins/package/bootc"
	_ "air-traffic-control/backend/plugins/package/dnf"
	_ "air-traffic-control/backend/plugins/package/rpmostree"

	// System service plugins
	_ "air-traffic-control/backend/plugins/system/auth"
	_ "air-traffic-control/backend/plugins/system/bmc"
	_ "air-traffic-control/backend/plugins/system/clock"
	_ "air-traffic-control/backend/plugins/system/cron"
	_ "air-traffic-control/backend/plugins/system/hardware"
	_ "air-traffic-control/backend/plugins/system/kernel"
	_ "air-traffic-control/backend/plugins/system/kubernetes"
	_ "air-traffic-control/backend/plugins/system/processes"
	_ "air-traffic-control/backend/plugins/system/security"
	_ "air-traffic-control/backend/plugins/system/sensors"
	_ "air-traffic-control/backend/plugins/system/service"
	_ "air-traffic-control/backend/plugins/system/ups"

	// Storage plugins
	_ "air-traffic-control/backend/plugins/storage/btrfs"
	_ "air-traffic-control/backend/plugins/storage/lvm"
	_ "air-traffic-control/backend/plugins/storage/mdraid"
	_ "air-traffic-control/backend/plugins/storage/zfs"

	// Share plugins
	_ "air-traffic-control/backend/plugins/share/nfs"
	_ "air-traffic-control/backend/plugins/share/smb"

	// Container plugins
	_ "air-traffic-control/backend/plugins/container/docker"
	_ "air-traffic-control/backend/plugins/container/podman"

	// Backup plugin
	_ "air-traffic-control/backend/plugins/backup/restic"

	// Mount plugin
	_ "air-traffic-control/backend/plugins/mount/rclone"

	// Logs plugin
	_ "air-traffic-control/backend/plugins/logs/journald"
	_ "air-traffic-control/backend/plugins/logs/wineventlog"

	// Disk & SMART plugin
	_ "air-traffic-control/backend/plugins/disk/smart"

	// Virtual machine plugins
	_ "air-traffic-control/backend/plugins/vm/hyperv"
	_ "air-traffic-control/backend/plugins/vm/libvirt"
	_ "air-traffic-control/backend/plugins/vm/lxc"
	_ "air-traffic-control/backend/plugins/vm/proxmox"

	// Telemetry plugin
	_ "air-traffic-control/backend/plugins/telemetry/glances"

	// Network & Firewall plugins
	_ "air-traffic-control/backend/plugins/firewall/firewalld"
	_ "air-traffic-control/backend/plugins/firewall/iptables"
	_ "air-traffic-control/backend/plugins/firewall/nftables"
	_ "air-traffic-control/backend/plugins/firewall/ufw"
	_ "air-traffic-control/backend/plugins/network/dhcpdns"
	_ "air-traffic-control/backend/plugins/network/ingress"
	_ "air-traffic-control/backend/plugins/network/interfaces"
	_ "air-traffic-control/backend/plugins/network/listeners"
	_ "air-traffic-control/backend/plugins/network/neighbors"
	_ "air-traffic-control/backend/plugins/network/snmp"
	_ "air-traffic-control/backend/plugins/network/tailscale"
	_ "air-traffic-control/backend/plugins/network/wireguard"

	// Database & NoSQL plugins
	_ "air-traffic-control/backend/plugins/database/nosql"
	_ "air-traffic-control/backend/plugins/database/sql"
	_ "air-traffic-control/backend/plugins/database/unified"
)
