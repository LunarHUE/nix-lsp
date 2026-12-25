package units

import (
	_ "embed"
	"slices"
	"sort"
	"strings"
)

//go:generate go run gen.go /tmp/corpus/repos/NixOS__nixpkgs

// knownText has a unit that nixpkgs defines or names on each line, sorted. gen.go
// writes it.
//
//go:embed known.txt
var knownText string

// Targets are the units of systemd.special(7) that other units are ordered against or
// started by, with those that belong to a NixOS option such as wantedBy first.
var Targets = []string{
	"multi-user.target", "network-online.target", "network.target", "timers.target", "sockets.target",
	"graphical.target", "default.target", "paths.target", "sysinit.target", "basic.target", "local-fs.target",
	"remote-fs.target", "network-pre.target", "nss-lookup.target", "time-sync.target", "shutdown.target",
	"bluetooth.target", "cryptsetup.target", "cryptsetup-pre.target", "emergency.target", "factory-reset.target",
	"final.target", "first-boot-complete.target", "getty.target", "getty-pre.target", "graphical-session.target",
	"graphical-session-pre.target", "halt.target", "hibernate.target", "hybrid-sleep.target", "initrd.target",
	"initrd-fs.target", "initrd-root-device.target", "initrd-root-fs.target", "initrd-switch-root.target",
	"initrd-usr-fs.target", "integritysetup.target", "kexec.target", "local-fs-pre.target", "machines.target",
	"nss-user-lookup.target", "poweroff.target", "printer.target", "reboot.target", "remote-cryptsetup.target",
	"remote-fs-pre.target", "remote-veritysetup.target", "rescue.target", "rpcbind.target", "sleep.target",
	"slices.target", "smartcard.target", "soft-reboot.target", "sound.target", "suspend.target",
	"suspend-then-hibernate.target", "swap.target", "system-update.target", "system-update-pre.target",
	"time-set.target", "tpm2.target", "umount.target", "usb-gadget.target", "veritysetup.target",
	"veritysetup-pre.target", "xdg-desktop-autostart.target",
}

// packaged are units that come from packages or have a computed name, so that nixpkgs
// does not spell them.
var packaged = []string{
	"auth-rpcgss-module.service", "k3s-agent.service", "k3s.service", "nfs-blkmap.service", "nfs-client.target",
	"nfs-idmapd.service", "nfs-mountd.service", "nfs-server.service", "nfs-utils.service", "nfsdcld.service",
	"rke2-agent.service", "rke2-server.service", "rpc-gssd.service", "rpc-statd-notify.service", "rpc-statd.service",
	"rpc-svcgssd.service", "rpc_pipefs.target",
}

// Known reports whether nixpkgs or systemd has a unit called name, such as
// sshd.service.
func Known(name string) bool {
	if slices.Contains(Targets, name) || slices.Contains(packaged, name) {
		return true
	}
	// Each probe moves to the start of a line, so the table needs no memory of its own.
	line := func(at int) (start, end int) {
		start = strings.LastIndexByte(knownText[:at], '\n') + 1
		if n := strings.IndexByte(knownText[start:], '\n'); n >= 0 {
			return start, start + n
		}
		return start, len(knownText)
	}
	at := sort.Search(len(knownText), func(i int) bool {
		start, end := line(i)
		return knownText[start:end] >= name
	})
	if at == len(knownText) {
		return false
	}
	start, end := line(at)
	return knownText[start:end] == name
}
