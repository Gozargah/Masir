# Linux checks in Lima VMs

`make lima-test` boots throwaway Linux guests with [Lima](https://lima-vm.io), installs
masir as the service in each, and checks the parts that only exist on Linux: the systemd
unit and the OpenRC script, their capability bound, the sandbox, the TUN, the service's ownership of its socket,
and SELinux.

It is not part of `make test`: it needs `limactl`, boots virtual machines and downloads
cloud images on the first run. Run it when a change touches the Linux service
(`apps/masir/service_linux.go`, `service_openrc_linux.go`), the daemon's privileges, TUN, the update path, or
SELinux.

`make lima-cli-test` is a separate check of the command line in a real terminal; see
[cli-e2e.md](cli-e2e.md).

## Setup

macOS:

```sh
brew install lima qemu      # qemu is for the Arch guest (see below)
```

Linux: install Lima and QEMU for the host architecture; Lima uses QEMU/KVM there.

The first run downloads each guest's cloud image (roughly 0.5–0.6 GB per distro). Lima
caches images by URL, so later runs and other instances reuse them. The Arch ARM image
does not boot under Virtualization.framework, so the `arch` guest is pinned to QEMU in
`scripts/lima/distros.conf`; on Apple Silicon that means `brew install qemu`.

## Running

```sh
make lima-test                          # ubuntu, arch, fedora, alpine
make lima-test LIMA_FLAGS="--only arch,fedora"
bash scripts/lima-test.sh --geo         # also run `masir update geo` in each guest
bash scripts/lima-test.sh --containers  # also masir in Docker, on ubuntu and alpine
bash scripts/lima-test.sh --no-reboot   # skip the part that boots without IPv6
bash scripts/lima-test.sh --recreate    # delete and boot the guests again
bash scripts/lima-test.sh --keep        # leave them running (limactl shell masir-test-arch)
bash scripts/lima-test.sh --clean       # delete them afterwards
```

The guests are named `masir-test-<distro>` so they never collide with your own Lima
instances; `MASIR_LIMA_PREFIX` replaces `masir-test-`. Each check prints `PASS`, `FAIL` or `SKIP`; the script exits non-zero if any
check fails and ends with a summary. A copy of each guest's output is kept under
`dist/lima-logs/<distro>.log`, and the start log (image download, boot) under
`dist/lima-logs/masir-test-<distro>.start.log` — `tail -f` either one while the run is
going.

## What each guest proves

The guests with systemd run `scripts/lima/guest-test.sh` as root:

- `masir daemon enable --user <uid>` installs the service and the unit from the binary
  built for this host's architecture.
- The service is active, `CapabilityBoundingSet` is exactly
  `cap_chown cap_dac_override cap_net_admin cap_net_bind_service cap_sys_ptrace`,
  and `ProtectSystem=full`.
- `masir status` works as the served user over the peer-checked socket.
- A stray `masir daemon run` is refused ("the masir service owns this socket") and the
  service survives it.
- Inside the unit's mount namespace `/usr/bin` and `/etc` are read-only, and
  `/usr/local/lib/masir` stays writable for updates.
- When the host has `python3`, a one-link subscription is served from the host and the
  guest does `sub add` → `use` → `connect`; a `tun` device must appear and status must say
  TUN. The local DNS resolver must listen on `127.0.2.2:53`: the script first sets
  `net.ipv4.ip_unprivileged_port_start` back to 1024, because Lima's 0 lets any process
  bind port 53 and hides a missing capability. An app rule must match a program's first
  request after `masir rules add`, ten times in a row, and at once after the tunnel's
  address changed while a container keeps connecting, five times. The host answers those requests, because a reply lost on the internet
  looks like a rule that didn't match; this is a `SKIP` without `curl` and `nft` in the
  guest. With systemd-resolved masked, the tunnel must still answer lookups through the
  nftables rule, or, without `nft`, refuse to start and name it. Without `python3` these
  steps are a `SKIP`, not a failure.
- No packet to a probed address leaves past the tunnel while the service restarts into a
  new version or gets a new unit; a plain restart proves that the count sees them. With a
  version that hangs, traffic still waits after 20 seconds and leaves directly again when
  the script looks 14 seconds later. With one that crashes it does when the script looks
  after eight. This needs `nft` and a `curl` with HTTP/2
  in the guest, and is a `SKIP` without them.
- A latency measurement leaves by the network interface and not by the tunnel, also for a
  config that sets a socket mark of its own.
- masir works without IPv6: with the `disable_ipv6` sysctl, and after a boot with
  `ipv6.disable=1`, for which `scripts/lima-test.sh` restarts the guest and runs this part
  and the inbound checks again. It is skipped where `scripts/lima/ipv6-boot.sh` doesn't know
  the boot loader.
- On Fedora (SELinux) it switches to Enforcing, checks the daemon runs in
  `unconfined_service_t`, that the audit log has no denials, and — when `semanage` is
  installed — that an `fcontext` rule exists for the service binary.
- `--geo` runs `masir update geo --force` and checks the service is still active.

Then they run `scripts/lima/root-test.sh`, the same machine with root as its operator: no
`SUDO_UID`, and `sudo` hidden behind a private mount. Root connects without a service,
installs a service that serves uid 0, adds a subscription, restarts, reconciles the unit and
removes it. It also checks both guards: a root shell is refused where the service serves the
regular user, and the regular user where it serves root. It never uses the host, so
`bash root-test.sh` works in any guest with `/tmp/masir` and the two geo files.

Alpine runs `scripts/lima/openrc-test.sh` instead of the systemd scripts, which checks the same promises under
OpenRC, and what is different there: `supervise-daemon` restarts a daemon that exits cleanly,
so `masir daemon stop` has to keep it stopped, also when a restart follows at once. The guest
is then rebooted, where the service and the tunnel must come back, and the service removed.
All of that runs twice: for the regular user, and for a root login that the service serves.

Every guest then runs three scripts for both kinds of person, the regular user and a root login:

- `scripts/lima/leftover-test.sh`: after a `kill -9`, `status`, `doctor`, `connect` and
  `disconnect` name what is left, `disconnect` removes it with and without a terminal, and
  nothing is removed while a daemon, a restarting service or an update's hold uses it. One daemon
  is killed while its tunnel is on trial. Root never reads about sudo or a password. The script
  gives the guest's user a password, and takes it back.
- `scripts/lima/setup-test.sh`: `masir export` and `masir apply` against the service. A setup is
  applied, and applying it or its export again changes nothing. A file that can't be right, a
  subscription that can't be downloaded, a taken port and files that can't be saved each end
  with their exit code and leave the files and the running proxy as they were. `sudo masir
  apply` is refused for the regular user, with the whole command to run instead.
- `scripts/lima/trial-test.sh`: the tunnel's trial over a real SSH connection, from a network
  namespace in the guest. A tunnel that leaves the session alone can be kept, with a code or,
  without a terminal, by itself. A session from the internet stays outside the tunnel. A routing rule of the
  test's own makes a tunnel that cuts the session off all the same: that one goes away, and so
  does one that nobody confirms; the account can log in again after each. It does this for `masir connect`,
  also from `su -` and `sudo su -`, which clear sshd's variables, and for `masir daemon start`,
  `restart` and `enable` with a saved tunnel. An update's restart in the middle of a trial has to
  leave the tunnel off, and a setup isn't applied during one. It takes about a quarter of an
  hour. The other scripts connect with `--yes`, because they run over SSH too.

Ubuntu and Alpine then run `scripts/lima/doas-test.sh`: masir for an account that has `doas`
and can't run `sudo`. Lima needs `sudo`, so it stays, and only the group of Lima's account may
run it meanwhile. With `nopass`, with `persist` and with a password every time, the service is
installed, stopped, started, restarted and removed, and the tunnel's daemon started without a
service; without a terminal masir has to say what to do at once. Then a rule for masir alone, no
rule, no `doas.conf`, a script that calls itself `sudo`, neither tool, and the tunnel's trial
over SSH, also from a `doas su -` shell. At the end sudo is back for everybody, and the account
is unknown to sudo, allowed by both tools, refused by both, or allowed only another command.
Allowed with a password but without a terminal, masir has to say what to do itself, with and
without `doas` there.
Ubuntu repeats that with classic sudo after its own sudo-rs. `ONLY=persist` picks one part. Where `doas` isn't
packaged for `apk` or `apt` it is a `SKIP`. A step that doesn't end is killed after a minute and
fails with what was on its screen; when the same step does so twice, the run stops.

`--containers` installs Docker on Ubuntu and Alpine and runs `scripts/lima/container-test.sh`
with the Dockerfile from [containers.md](containers.md): proxy mode without privileges, TUN
mode with the documented options, DNS leaks, app rules, a clean `docker stop`, and the same for
an image whose user is root. Alpine's
strict `rp_filter` makes it the harder host.

The leftover, trial, doas, setup and container tests take a lock, `/run/masir-test`, so two of
them can't run in one guest at once. Every script has a limit in the guest, a command on a terminal has one of a minute, and the
whole run stops after two hours (`MASIR_LIMA_LIMIT`, in seconds). The second command that hangs
ends its script.

## Adding a distro

Edit `scripts/lima/distros.conf`; one tab-separated line per guest:

```text
name    template            vm-type  flags
debian  template:debian     auto
```

`template:` names come from `limactl start --list-templates`. `vm-type` is `auto` or
`qemu`; `flags` is `selinux`, `qemu-required` or `openrc`. Nothing else needs changing:
the guest script detects the regular user, systemd and SELinux on its own.

## Notes and limits

- The guests run the *current checkout*: a Linux binary is cross-compiled for the host
  architecture and copied in. There is no repo mount inside the guests.
- `limactl copy` drives the guest's `rsync`; old images (the Arch one) ship a broken
  `rsync`, so the harness uses the SSH config Lima writes and `scp` instead.
- Fedora's Cloud image starts with SELinux permissive; the guest script switches it to
  enforcing. If `dnf` cannot reach the mirrors, `semanage` stays missing and that one
  check is a `SKIP`; the `chcon` label, the domain and the audit log are still checked.
- This is not a CI test: GitHub's runners have no nested virtualization for these
  guests. It is a local check, on the machine that will run the release.
- If Lima's image download dies (the Ubuntu image ended with an `unexpected EOF` here),
  the next `limactl start` starts it from zero. The image is cached by URL; to avoid that,
  fetch it yourself with `curl -L -C -` and start the instance once with
  `--set '.images=[{"location":"/path/image.qcow2","arch":"aarch64","digest":"sha256:…"}]'`.
  The instance is then reused by `make lima-test` as usual.
