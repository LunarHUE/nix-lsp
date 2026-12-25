#!/usr/bin/env python3
"""Regenerates programs.txt: every program of some common nixpkgs packages, in the
revisions that the channels below point at now. Needs nix, zstd, brotli and the network.
nixls itself only reads the result.

The lists come from the file listings of cache.nixos.org, which are complete. A package is
left out when a listing is missing, because half a list proves nothing.
"""

import concurrent.futures
import json
import os
import posixpath
import re
import subprocess
import urllib.error
import urllib.request

CHANNELS = ["nixos-25.05", "nixos-25.11", "nixos-26.05", "nixos-26.11", "nixos-unstable"]
SYSTEMS = ["x86_64-linux", "aarch64-linux"]
PACKAGES = """
acl age alsa-utils ansible apacheHttpd aria2 attr audit autoconf automake awscli2 b3sum babashka
bash bash-completion bashInteractive bat bc bcache-tools bind binutils bison bluez borgbackup
bridge-utils btop btrfs-progs bubblewrap buf bun bzip2 cachix cargo ccache cdrkit certbot chrony
cifs-utils clang cloud-utils cmake conntrack-tools consul coreutils coreutils-full cpio cron
cryptsetup cups curl curlFull curlMinimal dash dbus ddrescue deadnix debootstrap delta deno devenv
dhcpcd dialog diffutils dig direnv dmidecode dnsmasq dnsutils docker docker-client docker-compose
dos2unix dosfstools doppler dpkg duf dust e2fsprogs efibootmgr efitools envsubst ethtool exfatprogs
expect eza f2fs-tools fakeroot fd fdupes ffmpeg ffmpeg-full ffmpeg-headless ffmpeg_7 file findutils
fio fish flex flock frr fswatch fuse fuse3 fzf gawk gcc gdb getent gettext gh git git-crypt
git-lfs gitFull gitMinimal glab glib glibc glow gnugrep gnumake gnupatch gnupg gnupg1 gnupgMinimal gnused
gnutar gnutls go go-task gptfdisk graphviz grim grpcurl gum gzip haproxy hdparm helmfile hexdump
hostname htop httpie hyperfine iconv imagemagick inetutils inotify-tools iotop iperf iperf3 iproute2
ipset iptables iputils isync iw iwd jaq jc jq just k3s k9s kbd keepalived kexec-tools killall kmod
kubectl kubernetes-helm kustomize lego less libarchive libcap libnotify libressl libuuid
libvirt libxml2 libxslt lm_sensors logrotate lsb-release lshw lsof lvm2 lynx lz4 lzip lzop man mariadb
mbuffer mdadm meson mkcert moreutils mosquitto mount mpc msmtp mtools multipath-tools mysql80 nano nats-server
ncdu ncurses neovim net-tools netcat netcat-gnu netcat-openbsd nettools networkmanager
nfs-utils nftables nginx ninja nix nix-diff nix-index nix-output-monitor nix-prefetch-git
nix-tree nix-update nixfmt nixfmt-rfc-style nixos-rebuild nixos-rebuild-ng nixpkgs-fmt nmap nodejs
nodejs_20 nodejs_22 nodejs_24 ntfs3g numactl nushell nvd nvme-cli opentofu openldap openssh openssl openvpn
p7zip pamtester pandoc parallel parted patch patchelf pciutils perl pigz pinentry-curses pipewire pkg-config
playerctl pnpm podman poppler-utils postfix postgresql postgresql_14 postgresql_15 postgresql_16 postgresql_17
powertop pre-commit procps protobuf psmisc pulseaudio pv python3 python311 python312 python313 pwgen qemu
qemu-utils qemu_kvm qrencode rclone redis replace-secret restic ripgrep rsync ruby runc rustc rustfmt
s3cmd samba screen sd sdparm sg3_utils shadow shellcheck shfmt skopeo slurp smartmontools socat sops
sqlite squashfsTools ssh-to-age sshfs sshpass statix strace stress stress-ng sudo swaks swaylock
syncthing sysbench sysstat systemd tailscale tcpdump time tini tinyxxd tmux toybox traceroute tree treefmt
tzdata udev ueberzug unixODBC unixtools.arp unixtools.column unixtools.fdisk unixtools.fsck
unixtools.getent unixtools.getopt unixtools.hexdump unixtools.hostname unixtools.ifconfig
unixtools.killall unixtools.locale unixtools.logger unixtools.more unixtools.mount
unixtools.netstat unixtools.ping unixtools.ps unixtools.quota unixtools.route unixtools.script
unixtools.sysctl unixtools.top unixtools.umount unixtools.watch unixtools.whereis unixtools.write
unixtools.xxd unzip usbutils util-linux util-linuxMinimal uv valgrind vim virtiofsd w3m watchexec wget which
whois wireguard-tools wireshark-cli wirelesstools wl-clipboard wol wpa_supplicant xauth xclip xdg-user-dirs
xdg-utils xdotool xfsprogs xh xmlstarlet xorriso xsel xxHash xxd xz yamllint yarn yq yq-go yt-dlp zellij
zfs zig zip zoxide zsh zstd
""".split()

EXPR = """
{ url, names, systems }:
let
  sets = map (system: import (fetchTarball url) { inherit system; config = { }; overlays = [ ]; }) systems;
  of = pkgs: name:
    let package = pkgs.lib.attrByPath (pkgs.lib.splitString "." name) null pkgs;
    in builtins.tryEval (if package == null then null else "${pkgs.lib.getBin package}");
in map (pkgs: builtins.listToAttrs (map (name: { inherit name; value = (of pkgs name).value; }) names)) sets
"""

PLAIN = re.compile(r"^[A-Za-z0-9_\[][A-Za-z0-9_.+\-\[]*$")


def get(url):
    for attempt in range(4):
        try:
            with urllib.request.urlopen(url, timeout=60) as response:
                return response.read()
        except urllib.error.HTTPError as err:
            if err.code == 404:
                return None
        except OSError:
            pass
    raise SystemExit(f"cannot read {url}")


listings = {}


def listing(store_path):
    """Returns the tree of files in a store path, or None if the cache does not have it."""
    key = os.path.basename(store_path)[:32]
    if key not in listings:
        data = get(f"https://cache.nixos.org/{key}.ls")
        if data is not None:
            if data[:1] != b"{":  # the cache does not always say how it is packed
                tool = "zstd" if data[:4] == b"\x28\xb5\x2f\xfd" else "brotli"
                data = subprocess.run([tool, "-dc"], input=data, capture_output=True, check=True).stdout
            data = json.loads(data)["root"]
        listings[key] = data
    return listings[key]


def find(path, hops=0):
    """Returns the entry at an absolute path in the store after links, {} if there is none,
    or None if that is not known."""
    parts = path.split("/")
    store_path, names = "/".join(parts[:4]), parts[4:]
    entry, at = listing(store_path), store_path
    if entry is None or hops > 8:
        return None
    for i, name in enumerate(names):
        entry = entry.get("entries", {}).get(name)
        if entry is None:
            return {}
        at += "/" + name
        if entry["type"] == "symlink":
            target = posixpath.normpath(posixpath.join(posixpath.dirname(at), entry["target"], *names[i + 1 :]))
            return find(target, hops + 1) if target.startswith("/nix/store/") else {}
    return entry


def programs(store_path):
    """Returns the names in bin, and those only in sbin, or None if that is not known."""
    dirs = [find(store_path + "/bin"), find(store_path + "/sbin")]
    if None in dirs:
        return None
    bin, sbin = ({n for n, e in d.get("entries", {}).items() if e["type"] != "directory" and PLAIN.match(n)} for d in dirs)
    return bin, sbin - bin


def paths(channel):
    revision = get(f"https://channels.nixos.org/{channel}/git-revision").decode().strip()
    args = f'{{ url = "https://github.com/NixOS/nixpkgs/archive/{revision}.tar.gz"; names = builtins.fromJSON {json.dumps(json.dumps(PACKAGES))}; systems = {" ".join(json.dumps(s) for s in SYSTEMS).join("[]")}; }}'
    out = subprocess.run(
        ["nix-instantiate", "--eval", "--strict", "--json", "--expr", f"({EXPR}) {args}"],
        capture_output=True, text=True,
    )
    if out.returncode:
        raise SystemExit(out.stderr)
    return revision, json.loads(out.stdout)


def main():
    with concurrent.futures.ThreadPoolExecutor(3) as pool:
        found = list(pool.map(paths, CHANNELS))
    sets = [s for _, pair in found for s in pair]
    wanted = sorted({p for s in sets for p in s.values() if p})
    with concurrent.futures.ThreadPoolExecutor(24) as pool:
        has = dict(zip(wanted, pool.map(programs, wanted)))
    lines = []
    for name in sorted(set(PACKAGES)):
        lists = [has[s[name]] for s in sets if s[name]]
        if not lists or None in lists:
            print(f"left out {name}: {'no package' if not lists else 'no listing'}")
            continue
        every = set.intersection(*(bin for bin, _ in lists))
        some = set.union(*(bin | sbin for bin, sbin in lists)) - every
        if every or some:
            lines.append(" ".join([name, *sorted(every), *("~" + n for n in sorted(some))]))
    with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "programs.txt"), "w") as out:
        out.write("# The programs of common nixpkgs packages, from these revisions:\n")
        for channel, (revision, _) in zip(CHANNELS, found):
            out.write(f"#   {revision} {channel}\n")
        out.write("# A ~ marks a program that some of them lack, or have in sbin only.\n")
        out.write("# Regenerate with internal/analysis/packages/programs.py\n")
        out.write("\n".join(lines) + "\n")


main()
