# VaporOS internal contracts

This file is the single source of truth for every interface between the
pieces of VaporOS: files on disk, the HTTP API, the session protocol,
the update format, the kernel command line, unit names and the serial
lines the test harness reads. Change a contract here first, then in code.

## Product in one paragraph

VaporOS is an immutable, CachyOS-based appliance that turns a PC with an AMD
GPU into a headless Steam streaming box. The root filesystem is a read-only
erofs image in one of two A/B slot partitions. `/etc` is an overlay and
`/var` lives on the data partition. A Go daemon, `vosd` (the `vos` binary,
subcommand `daemon`), serves a web UI on port 80. That UI manages Sunshine,
pairing, updates, storage and power, and it runs the installer when booted
from the ISO. gamescope renders Steam on a forced *virtual* connector, and
Sunshine captures it with KMS. The virtual display follows each Moonlight
client's resolution, fps and HDR. A physical monitor only ever shows a
welcome screen (URL + QR), drawn by `vos welcome`, and never a terminal.

## Binary

There is one static Go binary, `/usr/bin/vos` (module
`github.com/jasperaelvoet/vaporos`, `CGO_ENABLED=0 GOAMD64=v3`). It is
multi-call:

| argv | What runs |
| --- | --- |
| `vos daemon` | `vosd`: web UI/API, policy, updates, display manager |
| `vos welcome` | welcome screen renderer (DRM master, dumb buffers) |
| `vos session begin` / `vos session end` | Sunshine prep-cmd hooks (run as `vapor`) |
| `vos session launch <steam-url>` | a game's Sunshine `detached` command (as `vapor`, never root): waits up to 90 s for gamescope's Wayland socket and a Steam holding `~/.steam/steam.pipe` (else, at the deadline, a `steam` process inside gamescope), then runs `steam <url>` with that Steam's `DISPLAY`, `WAYLAND_DISPLAY`, `GAMESCOPE_WAYLAND_DISPLAY`, `XDG_RUNTIME_DIR`, `XAUTHORITY`, `DBUS_SESSION_BUS_ADDRESS`. `steam://` URLs only; never starts a Steam of its own; always exits 0 |
| `vos install [flags]` | CLI install (dev and tests); the web installer uses the same code |
| `vos update [--from SRC] [--force] [--stage-only]` | fetch, verify and write the idle slot |
| `vos rollback` | next boot uses the other slot (rolling back to an older one holds the version left, see "Update state") |
| `vos status [--json]` | version, booted slot, both slots, staged/failed/held |
| `vos health` | boot health check (vos-health.service, see "Health") |
| `vos edid generate --out FILE [--modes-from FILE]` / `vos edid decode FILE` | EDID generator |
| `vos sign --key FILE\|env:VAR MANIFEST` / `vos keygen --out PREFIX` | ed25519 manifest signing |
| `vos ext validate DESCRIPTOR...` | build: load and check each source descriptor (`extension.json`: schema, every field, no `build` section); one problem per line on stderr as `<file>: <problem>`. Exit 0 when every one passes, 1 on any problem, 2 without a descriptor |
| `vos ext check-tree --id ID --descriptor FILE --tree DIR --base DIR [--other DIR]... [--json OUT]` | build: check an extension's image tree against its descriptor, the base and the extensions built before it; one problem per line on stderr (`<id>: <problem>`, warnings as `<id>: warning: <text>`), exit 1 on any. `--json` (on success) writes `{"permissions","runs_as_root","warnings"}` |
| `vos ext catalog --stage DIR --out DIR` | build: from `ext-<id>.raw`, `<id>.json`, `<id>.build.json` (check-tree's `--json`) and the optional `<id>.key` and `<id>.packages.txt` in DIR, write `extensions.list`, `extensions.json` (the manifest's `extensions` object) and `descriptors/<id>.json` (with the `build` section) |
| `vos ext digest FILE...` | prints `<fs-verity digest>  <file>` per file |
| `vos ext fetch [--from SRC] [--version V] [--state-dir DIR] [--seed [--repair]] [ids...]` | fetch and seal into the store the extension images of version V (default: the booted image's) from SRC (default: config.json's `update.source`; a registry at the tag V, replacing any tag in SRC). It reads and verifies V's signed manifest as `vos update` does and refuses a source that serves another version, then fetches the images the store lacks of `ids` (default: `wanted` ∪ the manifest's core; with `--seed` core is always added), with their requirements, as vosd does (see Extensions). It stops at a disk that cannot seal (fs-verity unsupported) or a source that cannot be reached, and without `--state-dir` fetches nothing when the boot report has reason `no-verity`; the images left are reported as not sealed. `--state-dir` uses DIR as `/var/lib/vos` (the installer's target). `--seed` (needs `--from`) then, under the update lock and then the store lock, writes `slots/a.json` from the manifest, `wanted` (the ids given less core; without ids an existing `wanted` stays, else it is written empty) and a new `pending` set with `tries` 2 of core and the ids given (with `--repair`, core only), with their requirements, as far as their images sealed (none when none did). It never writes `enabled`: the first boot is that set's trial, which `vos health` promotes. `--repair` first removes `slots/b.json`, `enabled`, `pending` and `failed` (`wanted` stays, and vosd proposes the rest of it through a trial). Prints `{"bytes":N,"total":N}` lines on stdout (the bytes of the run's missing images, never going down, ending at the total); exit 0 when every image is sealed, 1 when one is not or anything else fails (reasons on stderr; `--seed` still seeds what sealed), 2 on bad arguments |
| `vos ext launch [--app N\|--shortcut ID/KEY] [--] CMD [ARGS...]` | Steam launch dispatcher, run as `vapor` from the launch options `vos steam prepare` writes (see Extensions, Steam). Its options end at `--` or at the first other word, CMD, after which nothing is read: N is a Steam app id (decimal, 1–4294967295), ID/KEY an extension id, or the built-in owner `apps` (see Apps), and one of its shortcut keys, and at most one of them is given. What starts is, in order: `--app` or `--shortcut`; the `AppId=` of Steam's reaper line when CMD is one (as in Units, Display policy); `SteamAppId`, then `SteamGameId` in its environment. An id with the top bit set, or a shortcut's game id (`(appid << 32) \| 0x02000000`), names an extension's shortcut when `/var/lib/vos/ext/steam.json` lists one with that app id (`crc32("<owner>/<key>") \| 0x80000000`) or prepare's record holds it, and nothing otherwise. For an app it runs the launch hooks of the extensions steam.json lists in that app's `hooks` and `/run/vos/extensions.json` names as mounted, in that file's (catalog) order; for a shortcut, its extension's hook, refusing when that extension is not mounted (also when the report cannot be read); for a shortcut of `apps`, which no extension owns, the Apps hook built into `vos`, without looking at the report. A hook is Go in `vos` (`Helper.LaunchHook`) that may rewrite the command, add to its environment and name the directory it starts in (`Launch.Dir`: an absolute, clean path, or `""` for the dispatcher's own; any other is `hook-failed`); the programs a hook starts run without `LD_PRELOAD`, `LD_LIBRARY_PATH` and the `STEAM_RUNTIME*` and `PRESSURE_VESSEL*` variables, while the command keeps Steam's environment. It then changes to `Launch.Dir` when a hook named one (failing that is exit 1, as a command that cannot be run) and execs the command (looked up in `PATH` unless absolute; `argv[0]` as given); with no hook to run that is CMD with ARGS, the environment and the directory unchanged. A refusal, a hook's error or a hook that leaves no command is exit 1, with the extension, the code and the detail on stderr and in a record for vosd: `$XDG_RUNTIME_DIR/vos/ext-messages/<unix nanoseconds>.json` (`/run/user/<uid>` without an absolute `XDG_RUNTIME_DIR`), `{"code":"not-mounted\|hook-failed\|<helper code>","id":"<extension id or apps>","key"?:"<shortcut key>","detail":"..."}` (`key`: the shortcut's key for a shortcut's launch, omitted otherwise; `not-mounted`: a shortcut whose extension is not mounted; `hook-failed`: a hook's error, or a hook that left no command; a helper's code: a hook's refusal its helper words, see Extensions, Dispatcher messages), written to a temp file and renamed, its `detail` on one line and cut to 300 characters so the record always fits what vosd reads. Once Steam stopped the launch (SIGTERM or SIGINT), which it checks after each hook, whatever the hook returned, and before the exec, it is exit 1 with no record, and nothing more runs. Exit 2 on bad arguments, 1 when it refuses or CMD cannot be run |
| `vos ext action ID NAME [--args JSON]` | runs action NAME of extension ID through its helper (Go in `vos`, `Helper.Action`) in this process, with its shipped descriptor, its settings and its data areas; vosd runs it as `vapor` for every action whose `run_as` is not `root` (see Extensions, Control center). `--args` (or `--args=JSON`) is a JSON object. It refuses an extension `/run/vos/extensions.json` does not name as mounted, and an action with `run_as` `root` when it does not run as root. Exit 0 when the action ran, 1 when it failed (why, as the last line on stderr), 2 on bad arguments, 3 when the extension has no such action |
| `vos ext coolercontrol prepare` / `fans snapshot` / `fans restore` | the steps of the CoolerControl extension's `coolercontrold.service`, as root (see Extensions, CoolerControl): exit 0, 1 on failure (a failed `prepare` stops the start), 2 on bad arguments |
| `vos ext star-citizen fetch-installer --prefix DIR` | as `vapor` (it refuses as root), run by the star-citizen helper's install: downloads the RSI Launcher's installer that the publisher's `latest.yml` names into `DIR/installer/`, resuming and checking it, and prints `{"installer","version"}` (see Extensions, Star Citizen). DIR must be the prefix `state.json` records for a setup (not marked `removed`), its files in reach. When it refuses, the detail goes to stderr and then one line to stdout, `{"refused":"<code>"}` with one of its codes, which Install shows as that code's sentence; nothing else it prints reaches the card. Exit 0, 1 on failure, 2 on bad arguments |
| `vos ext truckersmp sync\|mp ets2\|ats\|handoff ets2\|ats ID NONCE\|setup\|copy-profiles` | TruckersMP's own commands, as `vapor` only (exit 2 as root or on bad arguments; see Extensions, TruckersMP): `sync` brings the mod's files up to date and prints `{"bytes":N,"total":N}` lines (`total` 0 while the whole size is not known; exit 3 while another sync runs, 4 when the version API does not vouch for a wanted game's core library, 5 when the files do not fit, after a `{"short":N}` line); `mp` starts multiplayer through Steam; `handoff` is what `mp` runs in the transient unit; `setup` copies the injector into the home data area; `copy-profiles` copies the Linux builds' profiles into the Proton prefixes. Exit 0, or 1 with the reason as the last line on stderr |
| `vos apps unpack --files-root R --archive=REL` / `installers --files-root R` / `verify --files-root R` / `fetch --files-root R` / `scan --root R [--check REL]` / `cls-fix --root R --watch PID` / `purge --dir D` / `bsdtar` | Apps' own commands, as `vapor` only (exit 2 as root or on bad arguments), which vosd runs through `sysd.GamerCommand` (`sysd.AsGamer`'s `runuser`) so that root never reads an archive, a `.lnk` or a prefix's tree (see Apps). R must be the files root (`unpack`, `installers`, `verify`, `fetch`) or the root (`scan`, `cls-fix`) of an app apps.json records, REL is given in the `--archive=REL` form only, and D a trash folder (`.trash-<id>-<n>`) in a place's `apps/` folder, on a drive that is connected (as Apps, *Places*, judges it; each command judges the place it matched). `unpack` unpacks the archive `R/files/REL` (Apps, *Unpack*), with `{"bytes":N,"total":N}` progress lines on stderr (`total` 0 when only the bytes written are known), and prints `{"bytes":N}`, with `"installers":[…]` for an `installer-archive` app; `installers` lists an `installer-archive` app's `files/setup/` again and prints `{"bytes":N,"installers":[…]}`; `verify` checks an installing app's files against the MD5 lists among them (Apps, *Checking the files*), with `{"bytes":N,"total":N}` progress lines on stderr, and prints `{"checked":"ok|damaged|unchecked","damaged":[…],"files":N,"bytes":N}`; `fetch` downloads the ready-made setup being added to the app into its `.vos-part` and checks it against the size and SHA-256 its list has (Apps, *Ready-made setups*), with `{"bytes":N,"total":N}` progress lines on stderr, and prints `{}`; `cls-fix` is an install run's watcher (Apps, *Launch hook*, FitGirl's unarc.dll), which the launch hook starts detached, which prints nothing, appends to `R/.vaporos/install.log` and exits 0 once PID is gone (or after 12 hours); `scan` prints `{"candidates":[…],"used":N}` (Apps, *Scan*; each candidate with `"new":true` when it, or its `.lnk`, was modified after `.vaporos/installing`, which vosd's pick goes by and does not record), with `--check` only `{"candidate":{…}}` for the one program REL, which a person typed; `purge` deletes D (`rm -rf --one-file-system`, done in Go on descriptors) and prints `{}`, also when D is gone already; `bsdtar [--zip]` is `unpack`'s sandboxed re-exec (`/proc/self/exe apps bsdtar`, the archive as fd 3; Apps, *Unpack*), which only `unpack` runs, writes nothing to stderr and execs `/usr/bin/bsdtar` (exit 125 when its sandbox cannot be set up). When one refuses, it writes the detail to stderr and then `{"refused":"<code>"}` to stdout, one of its codes: `drive-not-connected` or `files-missing` (the place's judgement; `purge` only checks that the drive is mounted at its folder), `unpack`'s `bad-archive`, `udf-disc`, `multi-part`, `no-space` and `unpack-failed`, `installers`' `unpack-failed`, `verify`'s `verify-failed`, `fetch`'s `fetch-failed`, `mismatch` and `no-space`, `scan`'s `scan-failed` and `--check`'s `not-a-program`, and `purge`'s `purge-failed`. Exit 0, 1 when it refuses or fails |
| `vos index IMAGE` | writes `IMAGE.idx`, the block index of a root image (the build runs it; see "Block index") |
| `vos steam prepare [--unwrap]` | as `vapor`, before every start of Steam and after every stop (`vos-gamescope.service`), and from vosd when `dispatcher` turns false and that unit is down or stops within 30 s: brings Steam's files in line with `/var/lib/vos/ext/steam.json` (compatibility tools, launch options through `vos ext launch`, shortcuts and their art, branches) within 5 s; `--unwrap` takes the dispatcher and VaporOS's compatibility tools back out, which vosd runs right before a restart or power off of its own whose next start goes back to a VaporOS built before extensions (see Extensions, Steam, Going back). Does nothing as root; exit 0, 2 on bad arguments |
| `vos-generator` (argv[0], systemd generator symlink) | mount units and SSH from config.json; wants for the services of mounted extensions and the trial drop-in (see Units) |
| `vos version` | prints the version |

The build embeds the version with `-ldflags "-X main.version=… -X main.commit=…"`.

## Paths

| Path | Owner | What |
| --- | --- | --- |
| `/usr/lib/vos/image.json` | build | `{"version","channel","git","kernel","rollback_index","debug":bool}` for the running image |
| `/usr/lib/vos/cmdline` | build | kernel args every VaporOS entry carries (one line) |
| `/usr/lib/vos/keys/*.pub` | build | trusted update-signing keys (base64 raw 32-byte ed25519 public key, one line) |
| `/usr/lib/firmware/edid/vaporos.bin` | build (`vos edid generate`) | the default virtual-display EDID |
| `/usr/share/vos/` | build | templates (sunshine.conf defaults, apps.json), static assets |
| `/var/lib/vos/config.json` | vosd | machine configuration (schema below) |
| `/var/lib/vos/auth.json` | vosd, installer | `{"user":"admin","hash":"$argon2id$…"}`, mode 0600 |
| `/var/lib/vos/sessions.json` | vosd | web sessions `{sha256(token): {csrf, expires}}`, mode 0600 |
| `/var/lib/vos/update-state.json` | vosd, `vos update` | see "Update state" |
| `/var/lib/vos/clients.json` | vosd | learned Moonlight client modes, one entry per client and mode: `{"<name> WxH@R": {name,w,h,fps,hdr,last_seen}}` (a file keyed by name alone, without `name`, is read as that client's one mode), at most 64, the least recently seen dropped first; every entry's mode stays in the learned EDID (newest first, up to the 30 extra modes) until DELETE `/display/modes/{mode}` removes it |
| `/var/lib/vos/screens.json` | vosd | each Moonlight device's screen for interface scaling (see Units, Display policy, *Scaling*), mode 0600: `{"screens":{"<id>":{"name","mac","ip","kind","size","steam_auto":bool,"modes":["WxH@R"],"guess","guess_from","last_seen","ui_scale","game_dpi"}},"hints":{"<mac or ip>":{"kind","w","h","dpr","touch","at","you"?:bool,"ip"?}},"handback_pending":bool}`. `<id>`: the first 12 hex digits of the sha256 of the screen's key; `kind` `""` is automatic, else the user's pick; `size` 0.4–2.5, 1.0 by default, kept unrounded (so a size adopted from Steam gives Steam's value back); `steam_auto`: the screen uses Steam's own automatic scale; `modes`: the last 4 modes it asked for, newest first; `guess` and `guess_from`: the last inference without the user's pick; `ui_scale` and `game_dpi`: the last Steam scale and `Xft.dpi` applied (`ui_scale` 0 on Steam's own automatic scale). A hint is what a browser on that device reported (POST `/display/hint`), keyed by its MAC, else its IPv4 address: the kind derived from its User-Agent (the User-Agent itself is never stored), its CSS screen `w`×`h`, `dpr`, `touch` points and when (`at`); `you` marks a kind picked at pairing (POST `/sunshine/pair` `kind`), which a later hint keeps until the device's first session with a key makes it its screen's `kind` (the hint's `kind` is then `unknown` until its browser tells it again); `ip` is the IPv4 address it came from, so that when one MAC goes with several IPs the IP must match too. Nothing is kept for an address several devices share, nor taken from a hint kept there (see Display policy, *Scaling*). At most 64 screens and 64 hints, the least recently seen dropped first; a hint lasts 180 days (24 h when keyed by IP), a screen keyed by `name@ip` 7 days after it was last seen. vosd keeps it in memory and writes it through atomically; a file that cannot be parsed is renamed `screens.json.bad` (replacing an older one) and started afresh. `handback_pending`: Steam still has to get its automatic scale back after `display.ui_scaling` was turned off |
| `/var/lib/vos/sunshine-api.json` | vosd | `{"user","password"}` for Sunshine's local API, mode 0600 |
| `/var/lib/vos/cmdline` | installer, vosd | machine-specific kernel args (boot disk, virtual connector + EDID) |
| `/var/lib/vos/steam-libraries.json` | vosd | `{"pending":["/var/mnt/<label>[/SteamLibrary]"]}`: adopted libraries still to be added to Steam's library list, which vosd changes only while Steam is not running (no `steam`, `steam.sh`, `steamwebhelper` or `gamescope*` process of `vapor`, and `vos-gamescope.service` inactive or failed) and only holding the Steam lock (`/run/user/1000/vos-steam.lock`, see Extensions, Steam; a registration that cannot have it within 2 s, or that finds Steam or gamescope's unit up once it has it, waits here for the next round). Without `/run/user/1000` (`vapor`'s manager is not running, so nobody can hold the lock or start Steam) it edits the list without the lock. `vos steam prepare` (Extensions, Steam) also adds every queued library whose `steamapps/` is there, right before each Steam start, since a Steam that starts at boot and keeps running gives vosd no moment to; vosd then finds it listed and drops it |
| `/var/lib/vos/firmware/edid/vaporos.bin` | vosd | EDID with learned modes; overrides the image one via `firmware_class.path=/var/lib/vos/firmware`. vosd also hands each new version to the running kernel, best effort: it writes `/sys/kernel/debug/dri/<minor or PCI address>/<C>/edid_override`, re-probes the connector by switching its sysfs `status` to `on-digital` and back to `on`, and sends a `change` uevent with `HOTPLUG=1`. It counts only when the connector's sysfs `edid` then matches. vosd skips this during a stream (it applies at `session.end`) and when the new EDID drops the mode on screen. If the kernel refuses, or gamescope does not reach a mode added this way within 15 s, vosd stops trying until the next boot and the mode applies after a reboot |
| `/var/lib/vos/health-ok` | `vos health` | JSON `{"gpu":bool,"stream":bool,"lan":bool,"lan_mac":"<address>"}` from the last good boot; `lan_mac` is the `address` of the network device that had the LAN, recorded only when it is the hardware's own (`addr_assign_type` 0, not random or set by software; omitted otherwise or when unknown) |
| `/usr/lib/vos/extensions.list` | build | the image's extension catalog (see Extensions) |
| `/usr/share/vos/extensions/<id>.json` | build | each extension's descriptor, with what the build verified |
| `/var/lib/vos/ext/` | vosd, initramfs, `vos health`, `vos ext fetch` | the extension store, sets and trial state (see Extensions) |
| `/run/vos/extensions.json` | initramfs | which extensions this boot mounted, and why others were skipped |
| `/var/lib/vos/ext/steam.json` | vosd | what the mounted extensions want in Steam, which `vos steam prepare` applies (see Extensions, Steam) |
| `/var/lib/vos/ext/ports` | vosd | the network ports of the running extensions, which `vos-firewall` opens to the local network (see Firewall) |
| `/run/vos/coolercontrol-fans.json` | `vos ext coolercontrol fans snapshot` | each fan's control mode (and a manual one's duty) and each amdgpu fan curve before CoolerControl took them, this boot (see Extensions, CoolerControl) |
| `~vapor/.local/state/vaporos/steam.json` | `vos steam prepare` | prepare's record of what VaporOS owns in Steam's files; vosd reads it through gamerfs, for display only and TruckersMP's `switch-branch`, and `vos ext truckersmp mp` before it counts on its launch hook (see Extensions, Steam) |
| `/run/user/1000/vos-steam.lock` | vosd, `vos steam prepare` | the Steam lock (flock) every writer of Steam's files holds (see Extensions, Steam) |
| `/run/user/1000/vos/ext-messages/` | `vos ext launch`, `vos ext truckersmp mp\|handoff` | the dispatcher's and helper commands' refusals for vosd, which publishes and deletes them (see Extensions, Steam) |
| `/run/user/1000/vos/truckersmp-mp.json` | `vos ext truckersmp mp` | the multiplayer flag TruckersMP's launch hook takes once (see Extensions, TruckersMP) |
| `~vapor/.local/share/vaporos/ext/truckersmp/` | `vos ext truckersmp` | TruckersMP's home data area: `bin/truckersmp-cli.exe`, the mod in `files/`, `manifest.json`, `partial/`, `.sync.lock` (see Extensions, TruckersMP) |
| `/var/lib/vos/ext/data/truckersmp/branch.json` | vosd | the Steam branch each game stays on for TruckersMP (see Extensions, TruckersMP) |
| `/var/lib/vos/apps.json` | vosd | the apps people added, their files, places, phases and programs, and the Steam keys given up (root's, 0644; see Apps) |
| `~vapor/.local/share/vaporos/apps/<id>/` | vosd, `vos apps`, the Apps hook, Proton | an app's root on the system drive: its uploads in `files/`, its Proton prefix, `.vaporos/` (see Apps, *Places*); or a split app's files root there, `files/` only; trash beside it as `.trash-<id>-<n>` |
| `/var/mnt/<name>/VaporOS/apps/<id>/` | vosd, `vos apps`, the Apps hook, Proton | an app's root, or a split app's files root, on a game drive, as on the system drive, with the drive's marker `.vaporos-drive` |
| `/run/vos/ext-trial-ok` | `vos health` | the number of the set whose extension trial passed health this boot (one line, written atomically), so vosd can promote it when health could not (see Health) |
| `/run/modprobe.d/vos-ext.conf` | initramfs | kernel module options of the mounted extensions |
| `/run/systemd/system.conf.d/50-vos-trial.conf` | initramfs | `[Manager]` `RuntimeWatchdogSec=60s`, on trial boots only (see Extensions, Trial and promotion) |
| `/run/vos/session.sock` | vosd | session protocol, mode 0660 root:vapor |
| `/run/vos/welcome.json` | vosd | what the welcome screen shows (below), mode 0600 (it holds the setup code) |
| `/run/vos/medium/vos/` | initramfs (live) | ISO contents: root.erofs, vmlinuz, initramfs.img, manifest.json(.sig) |
| `/run/vos/host` | initramfs (live) | read-only mount of the exFAT, FAT or NTFS partition the ISO is an `.iso` file on (Ventoy); absent when the ISO is a device |
| `/efi` | fstab automount of `PARTLABEL=vos_esp` | ESP (systemd-boot, `/vos/<ver>/{vmlinuz,initramfs.img}`, `loader/entries/vos-<ver>[+N[-M]].conf`). The initramfs gives the boot disk's partitions udev `link_priority=100` (`/run/udev/rules.d/61-vos-boot-disk.rules`); vos refuses an ESP that is not on the disk `/` is on |
| `/var/home/vapor` | tmpfiles | gaming user home (Steam, Sunshine config/state) |
| `/var/mnt/<label>` | generator | adopted game library disks (`/mnt` → `var/mnt`), mounted `nofail,noatime,nosuid,nodev,x-systemd.device-timeout=10s` (+`uid=1000,gid=1000` for ntfs3) |

Tests override these through the package variables in `internal/config`.

## Users

- `vapor` (uid/gid 1000) is created by sysusers. It is in groups `input render video seat audio`, has no password, lingers, and its home is `/var/home/vapor`. It runs gamescope, Steam, Sunshine and PipeWire as user units.
- `vosd` (root) reads and writes under `/var/home/vapor` and `/run/user/1000` only through `internal/gamerfs`: no symlink is followed in any component, every step is relative to a directory descriptor, and only regular files are read (bounded, non-blocking). The same holds in an app's root on a game drive (see Apps), reached from the drive's mount point. An upload's chunks are written in place through `gamerfs.OpenWriteAt(root, rel, perm, uid, gid)`: it opens the file `O_WRONLY|O_CREAT|O_NOFOLLOW` beneath root (the directories walked as descriptors and made as uid's when missing, 0700 unless the caller names a mode; with `gamerfs.NoMkdir()` a missing directory is an error instead, as for an upload's chunks, so a drive unmounted between the place's judgement and the write never gets folders in its empty mount point), sets uid, gid and perm through the descriptor when it created the file, and refuses a file that is not regular, has more than one link or is not uid's; it never truncates on open, so writes go to the offset the caller gives.
- Archives, `.lnk` files and the trees inside Proton prefixes are read only as `vapor` (`vos apps unpack`, `installers`, `verify`, `scan` and `purge`, through `sysd.GamerCommand`, as is `fetch`, so that root never talks to a vendor's server, and `cls-fix`, which the launch hook starts as `vapor`; see Apps), and libarchive reads an archive only in `vos apps bsdtar`, as `vapor` too, with no_new_privs, Landlock, a seccomp filter and resource limits (Apps, *Unpack*): in an app's roots vosd as root makes the folders, writes the uploads, `.vaporos/start` and the marker, moves the root into the trash, and looks at nothing but whether the root is a directory reached without a symlink (`gamerfs.StatDir`, which reads no entries), the marker, and the sizes and modification times of the uploads and of `.vaporos/installing`, all through gamerfs.
- `root` is locked.
- The web admin is `admin`, with the password in `auth.json` only (not a Unix account). Passwords are 8–1024 characters (`auth.ValidatePassword`), everywhere a password is set.
- Debug images (`image.json.debug=true`) autologin root on the ttyS0 serial console. Release images have no gettys at all.

## config.json (schema 1)

```json
{
  "schema": 1,
  "update":  {"source": "oci://ghcr.io/jasperaelvoet/vaporos", "channel": "main", "auto": "stage"},
  "power":   {"idle_shutdown": false, "idle_minutes": 15, "profile": "balanced"},
  "display": {"virtual_connector": "DP-1", "hdr": true, "extra_modes": ["2796x1290@120"], "ui_scaling": true},
  "storage": {"libraries": [{"uuid": "…", "label": "SATA1TB", "mountpoint": "/var/mnt/SATA1TB", "fstype": "ext4"}]},
  "ssh":     {"enabled": false, "keys": []},
  "web":     {"https": false, "allow_public": false}
}
```
A missing file or field means the default. `power.idle_shutdown` defaults to false; a new install sets it to true when a wired NIC supports Wake-on-LAN (magic packet, `power.WakeOnLANCapable`), so a PC is never switched off with no way to wake it remotely; a repair keeps the existing value. `power.profile` is the power plan, `power-saver`, `balanced` (the default) or `performance`: vosd makes it power-profiles-daemon's active profile at every start and whenever PUT `/power` changes it (see Units, *Power plan*). `display.ui_scaling` defaults to true: vosd sizes Steam's interface and the games' DPI for each device (see Units, Display policy, *Scaling*). Services change the shared config only through `config.Mutate` and read it through `Snapshot`/`View`. `update.channel` defaults to
`image.json.channel`. `auto` is `"stage"` (download and stage; applies on
next boot) or `"off"`.

## Kernel command line

A boot entry's `options` are built as: `vos.slot=<a|b>` + image cmdline + machine cmdline.
- **Image cmdline** (`/usr/lib/vos/cmdline`, and `manifest.cmdline` for a new image):
  `quiet loglevel=3 rd.udev.log_level=3 systemd.show_status=false rd.systemd.show_status=false vt.global_cursor_default=0 systemd.getty_auto=0 panic=10 console=ttyS0,115200`
- **Machine cmdline** (`/var/lib/vos/cmdline`): `vos.disk=<GPT disk GUID of the install disk, lowercase>`
  (written by the installer; the initramfs and `vos update` look for `vos_*` partitions only on that disk;
  without it the initramfs goes by `/dev/disk/by-partlabel` and `vos update` by the disk `/` is on, then the label),
  plus, on a machine with a supported GPU,
  `video=<C>:e drm.edid_firmware=<C>:edid/vaporos.bin firmware_class.path=/var/lib/vos/firmware`
- **Live ISO entry:** `vos.mode=live vos.label=VOS_LIVE vos.version=<version>` + the image cmdline.
  The initramfs mounts the device labelled `vos.label` (a written stick or a CD; the first 3 s are its alone),
  or else the first `*.iso` file, on any exFAT, FAT or NTFS partition, whose ISO 9660 label is `vos.label`
  and whose `/vos/manifest.json` has `version` = `vos.version` (Ventoy in normal mode, which cannot hook into
  systemd-boot). It waits 30 s for either, then reboots.
- **Test knobs:** `vos.health.fail=1` makes `vos health` fail on a counted boot or an extension trial (ignored otherwise). `vos.ext=0` mounts no extension. `vos.debug=1` is reserved.

`vos update` writes the new entry with the *new* manifest's cmdline. `vosd`
rewrites both slots' entries when the machine cmdline changes
(`update.ApplyMachineCmdline`: under the update lock, entries first and the
file last, keeping `vos.disk` unless the new cmdline names one).

## Disk layout (unchanged from bash `vos`, with slot sizing updated)

GPT:
1. `vos_esp` (vfat, 512 MiB, label `VOS_ESP`)
2. `vos_a`
3. `vos_b`
4. `vos_data` (ext4, label `vos_data`, rest of the disk)

Slot size: `clamp(3 × image size, 8 GiB, 16 GiB)`. The minimum disk is
`512 MiB + 2×slot + 8 GiB`. On `vos_data`: `var/`, `etc/{upper,work}`.
Mounting is done by the initramfs hook (erofs slot ro at `/`, data at `/state`,
`/var` bind, `/etc` overlay `index=off`, then the mounted extensions as a
read-only overlay on `/usr`, see Extensions). vos_data is ext4 with the
`verity` feature (`mkfs.ext4 -O verity -b 4096`; older installs get it at boot, or from a repair install's
`tune2fs -O verity` after `e2fsck`). It finds the partitions by GPT name
on the `vos.disk` disk (and reboots if that disk does not appear). Before any
reboot it takes, it renames an uncounted entry of the failing slot to
`+0-1` when the other slot has a bootable entry.

`loader.conf`:
```
timeout 0
editor no
auto-entries no
auto-firmware no
console-mode keep
```

Entry `vos-<ver>[+3].conf`:
```
title VaporOS
version <ver>
sort-key vapor
linux /vos/<ver>/vmlinuz
initrd /vos/<ver>/initramfs.img
options vos.slot=<s> <cmdline>
```

## Update format

The build writes `manifest.json` next to `root.erofs`, `vmlinuz` and `initramfs.img`:
```json
{"schema":1,"product":"vaporos","version":"20260929.123456","rollback_index":1790690000,
 "channel":"main","git":"<sha>","created":"2026-09-29T12:34:56Z","kernel":"7.2.8-1-cachyos",
 "cmdline":"quiet …","min_updater":1,
 "artifacts":{"root":{"name":"root.erofs","size":123,"sha256":"…"},
              "kernel":{"name":"vmlinuz","size":123,"sha256":"…"},
              "initrd":{"name":"initramfs.img","size":123,"sha256":"…"},
              "index":{"name":"root.erofs.idx","size":123,"sha256":"…"}}}
```
- `version` is the UTC build or commit time, `YYYYMMDD.HHMMSS`.
- `index` is optional (older updaters ignore it; `min_updater` stays 1): the block index of `root.erofs`, see "Block index". The build always writes it.
- `rollback_index` is the same instant as unix seconds (monotonic across dev and CI).
- The signature is `manifest.json.sig`: base64 of the ed25519 signature over the exact bytes of `manifest.json`.
- Private keys are base64 of the 64-byte ed25519 private key.
- The release public key is `keys/release.pub` in the repo. Debug builds also trust `dev.pub`; the dev key lives on the builder LXC and is never in git.
- The release key signs only in CI's `sign` job, which runs no package code; `build/build.sh` refuses to run with a release key in reach. Publishing waits for the VM test.
- A channel tag only ever moves to a manifest with a higher `rollback_index`. Cleanup never deletes a version a channel tag points to and keeps the newest 10 version-tagged versions per channel.

**Sources** (`vos update --from`, or `config.update.source` + `channel`):
- `oci://ghcr.io/jasperaelvoet/vaporos` with a tag, which is the channel (branch name, `main` by default). Pulled anonymously:
  1. `GET https://ghcr.io/token?scope=repository:jasperaelvoet/vaporos:pull&service=ghcr.io`
  2. manifest with `Accept: application/vnd.oci.image.manifest.v1+json`
  3. blobs by `org.opencontainers.image.title` annotation: `manifest.json`, `manifest.json.sig`, `root.erofs`, `vmlinuz`, `initramfs.img`, `root.erofs.idx` when the manifest names it, and each extension image `ext-<id>.raw`. Follow the 307 redirect; resume with `Range`. Block downloads (see "Block index") send `Range: bytes=A-B` and need a 206; they may reuse a storage URL for up to 2 minutes, and ask the registry again when it answers anything else.
  4. an extension image also with no tag at all, as the blob `/v2/<repo>/blobs/sha256:<sha256>`, which works while any tag still holds it (token, redirect and resume as above).
- `http(s)://host/dir/` or a local dir: the same files by name.

**Acceptance:**
- The signature verifies against any key in `/usr/lib/vos/keys`.
- `schema` = 1 and `min_updater` ≤ 1.
- `version` ≠ booted version, unless `--force`.
- `rollback_index` > booted image's, unless `--force` or `--allow-downgrade`.
- Without a picked version or `--force`: `rollback_index` > `held.rollback_index`.
- The version is not in `failed`, unless `--force`.
- Every artifact's size and sha256 match (for OCI, also its layer's digest and size), and every extension image's size, sha256 and fs-verity digest.
- Staging refuses (unless `--force`) while the running entry is on trial, or while it is marked bad and the idle slot's entry is bootable (a rollback waiting for a restart). Neither is recorded as `last_error`.

**Write order:**
0. Fetch kernel and initrd into `/var/tmp`, verified; a file the ESP already holds for an installed version (same size and sha256) is copied from there instead of downloaded. Then fetch and seal (`store.Put`) the extension images the new image needs (`wanted` ∪ its core, with requirements, as its manifest lists them) that the store lacks, before anything is unhooked. Before fetching, the data partition must have those images' bytes plus 2 GiB free, else the stage fails. On a boot whose report has reason `no-verity` no image is fetched, counted or given space (they could not be sealed), and a seal refused as unsupported stops the fetching: either way the new image then starts without them (logged). Any other failure fails the stage.
1. Under ext.lock: remove the idle slot's entries, then write `ext/slots/<idle>.json` from the new manifest (an empty `extensions` object when it has none). An image of step 0 that GC removed in between (no slot file named it yet) is fetched again.
2. Fill the idle slot partition with root: from the block index when the manifest has one (see "Block index"), else by streaming the whole file while hashing.
3. Re-read and verify.
4. Kernel and initrd to `/efi/vos/<ver>/` (tmp + rename).
5. Write entry `vos-<ver>+3.conf` last. The running entry stays a fallback: `+0-1` for a downgrade or the same version, re-blessed if it was at `+0` and the new version is newer. systemd-boot's NVRAM overrides (`LoaderConfigTimeout`, `LoaderEntryDefault`, `LoaderEntryPreferred`) are cleared; the installer clears them after `bootctl install` too.
6. Record `staged` in update-state (and `held` for a downgrade).

**Block index** (`root.erofs.idx`, made by `vos index root.erofs`): a 32-byte
header, then one hash per 4096-byte block of `root.erofs`, in order (the last
block may be shorter). Header: `VOSBIDX1`, the block size (u32 LE, 4096), the
hash size (u32 LE, 16), the image size (u64 LE, = `artifacts.root.size`),
8 zero bytes. A hash is the first 16 bytes of the block's SHA-256. erofs puts
every file's data on block boundaries, so files that did not change between
two images are the same blocks, only at other offsets. With the index, step 2 is:
1. Download the index (verified against the manifest) and read the slots: the
   idle slot's blocks where the new image puts them, and the booted slot's
   blocks up to the size its erofs superblock gives (`blocks << blkszbits` at
   byte 1024; the new image's size when it has none).
2. Every block of the new image the idle slot already holds stays (so a stage
   that stopped part way resumes there); one the booted slot holds anywhere is
   copied from it; the rest is downloaded. Runs of missing blocks are joined
   across gaps of up to 64 KiB, cut at 8 MiB, and fetched 8 at a time as
   `Range` requests of root.
3. Every block is checked against the index before it is written, and step 3
   still checks the whole image.

The updater streams the whole root instead when the manifest has no index, the
index is malformed, more than 3/4 of the image would be downloaded, the source
answers a range with the whole file, or a downloaded block or the read-back
does not match. A download that fails (network, cancel) fails the stage; the
next stage keeps the blocks already in the idle slot. While blocks are
fetched, `update.progress` `write` counts the bytes to download in `bytes` and
`total`; while the slots are read and blocks copied, `total` is 0.

**Update state** (`/var/lib/vos/update-state.json`):
```json
{"booted":"<ver>","staged":{"version":"<ver>","slot":"b","at":"RFC3339"},"failed":["<ver>"],
 "available":{"version":"<ver>","size":123,"checked":"RFC3339"},"checked":"RFC3339","last_error":"",
 "held":{"version":"<ver>","rollback_index":N}}
```
`available.size` is the most a stage downloads: the root plus the extension
images this machine would still have to fetch for it (Write order step 0; none
on a boot with reason `no-verity`). With the block index, less of the root is
downloaded.
On daemon start: if `staged.version` ≠ booted, and the staged entry has no
tries left (or is gone), append it to `failed` and clear `staged`. If it
equals booted, clear `staged` once the boot is no longer on trial.
`held` (omitted when unset) is the newest version the user went back from: set by
rolling back to an older slot or staging an older version; cleared by rolling
forward to it (or past it), by staging it or a newer one, or once a version at
or above it passes health.

## Health

`vos-health.service` is `RequiredBy=boot-complete.target`, `Before=boot-complete.target`, `Type=oneshot`, and runs on every installed boot. It runs `vos health`, whose checks are:
- `/state` is mounted rw and `/etc` is an overlay;
- `vosd` answers `GET http://127.0.0.1/api/v1/ping` within 60 s;
- `user@1000.service` is active;
- if `health-ok.gpu`, a DRM card with an amdgpu (or other supported) driver exists;
- if `health-ok.stream`, `vos-sunshine.service` is active;
- if `health-ok.lan`, the LAN is up within 60 s of the start (the check runs alongside the others): some network device (an interface with `/sys/class/net/<if>/device`; not `lo`, bridges or tunnels) that is up (`IFF_UP` in its `flags`; without `flags`, a readable `carrier`) with `carrier` 1 has an IPv4 address that is neither loopback nor link-local, or a global or unique local IPv6 one. If none has by the deadline, it fails when no network device has the `address` `health-ok.lan_mac` (the device is gone; not checked without `lan_mac`), when a wired one (`type` 1, without `wireless` or `phy80211`, and neither `DEVTYPE=wlan` nor `DEVTYPE=wwan` in its `uevent`) or the one with the `address` `lan_mac` is down (NetworkManager brings up every wired device, also without a cable, while a radio or modem may be down for a switch or a missing SIM), or when a network device has a link without such an address; when every network device is up with `carrier` 0, or down and neither wired nor the `lan_mac` one, or there is none (nothing is plugged in), it passes and keeps `health-ok.lan` and `lan_mac`;
- `vos.health.fail=1` forces a failure.

A check that `health-ok` does not require is still looked at once (the LAN
check: what it found by the time the others are done), and the result goes
into the new `health-ok`.

It exits non-zero only on a counted boot when another entry would boot once
this one runs out of tries, and on an extension trial (`/run/vos/extensions.json`
mode `pending`; see Extensions); otherwise a failing check is logged as degraded
and it exits 0. It writes `health-ok` unless it fails, and prints the
`VOS-HEALTH` serial line on every outcome. `FailureAction=reboot`, and
systemd-boot counting (or the trial's tries) does the rest. After an
extension trial that passes, it first writes the booted set's number (if
the report names one) to `/run/vos/ext-trial-ok` (temp + rename), so vosd
can still promote the set should the next step not get the lock. After a
good boot whose report mounted anything on purpose (mode other than `off`),
it takes ext.lock (waiting up to 30 s) and records the boot (proven images,
promotion; see "Trial and promotion"); a problem there is logged and never
fails the boot.

## Extensions

Extensions add software that is not part of the VaporOS image (Proton,
CoolerControl, TruckersMP, ...). They are curated: each is a directory in
`extensions/<id>/` of this repository, built by the same build as the image it
belongs to, against that image's exact packages, and listed in its signed
manifest. Each extension is itself immutable: one sealed, read-only image.

**Source** (`extensions/<id>/`): `extension.json`, the descriptor (schema 1,
unknown fields rejected; `internal/extensions/descriptor`), and `files/usr/...`,
copied into the image. A `steam.hooks` entry is `{"apps":[<app id>...]}`
and nothing more: the hooks of several extensions on one app run in catalog
order. A setting may be `"required": true` only when its `type` is `disk`:
a drive the extension cannot do without (see Control center). A `proxied`
`network.ports` entry's `upstream` port is none of the descriptor's
`network.ports`, whatever their proto: vosd or the extension's service
listens on each of those, on every address. No `network.ports` entry's port
or `upstream` port is a reserved port: 47990 (Sunshine's admin UI and API)
or 31911 (Steam's debugger; see Firewall, `descriptor.ReservedPort`). Integration
logic is Go in `vos`
(`internal/extensions/<id>`). Non-goals: no `/opt` or `/usr/local` payloads, no
AUR or DKMS, no `.ko`, no `sysusers.d` or `tmpfiles.d`, no confext, no plugin
stores that run code as root.

**Image** (`ext-<id>.raw`): an erofs whose only top-level directory is `usr/`,
made with `mkfs.erofs -T0 --all-root -U <uuid>`, compressed as the root is
(zstd in release builds); `<uuid>` is the name-based SHA-1 UUID (version 5) of
`vaporos-ext-<id>` in the URL namespace. It holds the extension's packages
(resolved from the base's own sync snapshot), less what their scriptlets and
hooks leave behind (anything outside `usr/`, and files of the base or a
requirement they redo, such as caches; the build warns when the extension
ships inputs for such a cache: icons, mime packages, schemas, GIO or pixbuf
modules), its `fetch[]` files (in `usr/lib/vos/ext/<id>/`, each noted with
its licence, URL and sha256 in `usr/share/licenses/<id>/fetched.txt`; a
`license_file`, the archive member holding the licence text, goes beside it
as `usr/share/licenses/<id>/<its base name>`), its `files/`, and
`usr/lib/vos/ext/<id>/{extension.json,packages.txt,module-options}`.
Installing the packages may only add to the base and the requirements: the
build fails if it upgrades, downgrades, reinstalls, replaces or removes a
package they have, or removes a path under `usr/` (a whiteout or opaque
directory in the overlay it installs into).
`module-options` lists the `module param` pairs the extension may set (one per
line). Its identity is its fs-verity digest: `fsverity digest --hash-alg=sha256
--block-size=4096`, no salt, as 64 hex digits. The build fails an image that:
ships anything outside `usr/`, or whose packages own a file there; ships a
path the base ships, or one another extension ships unless both are the same
file (bytes and mode, or symlink target); has a directory (even an empty one,
wherever it is) where either has a file or symlink, or one that merges with a
directory of theirs but has another mode, or with a directory of the base
that is not root's (the merged directory takes the image's mode and owner,
and every directory of an image is root's, `--all-root`; root is the owner of
the base's `/`), so a base directory not owned by root cannot be extended;
writes under
`usr/lib/systemd`, `usr/lib/udev`, `usr/share/dbus-1`, `usr/share/polkit-1`,
`usr/lib/security`, `usr/share/vulkan`, any other `*.d/` hook directory (one
not reviewed as harmless) or `usr/lib/vos/**` except
`usr/lib/vos/ext/<id>/**`, or anything under `usr/share/vos`, beyond the categories its
descriptor declares in `permissions` (`service`, `user-service`, `udev`,
`sysctl`, `modules`, `polkit`, `dbus`, `compat-tool`), with any
difference between declared and found failing too; ships `sysusers.d`,
`tmpfiles.d` (`usr/lib/tmpfiles.d` or `usr/share/user-tmpfiles.d`: a service
gets its directories from `StateDirectory=`, `RuntimeDirectory=`,
`CacheDirectory=` and `LogsDirectory=`, and vosd creates the data areas), `*.ko`,
`hwdb.d`, `ld.so.conf.d`, credentials (`usr/lib/credstore`,
`usr/lib/credstore.encrypted`: systemd imports sysctl, tmpfiles, sysusers and
SSH key settings from them), firmware (`usr/lib/firmware`, `updates/`
included), trust anchors and PKCS#11 modules (`usr/share/p11-kit`,
`usr/lib/pkcs11`, `usr/share/ca-certificates`), GIO modules, pixbuf loaders or
GSettings schemas (`usr/lib/gio/modules`, `usr/lib/gdk-pixbuf-2.0`,
`usr/share/glib-2.0/schemas`, whose caches are the base's, so they would
silently not load), network configuration (NetworkManager, networkd,
nftables, `net.*` sysctls), setuid/setgid files or file capabilities,
whiteouts or `trusted.overlay.*` xattrs; sets a sysctl key the base or another
extension sets; has a unit, alias, drop-in or dependency directory whose name ends
in `-` before `@` or its type (a systemd prefix drop-in applies to every unit
with that prefix), or that is, or is for, a `.mount`, `.automount`, `.swap`,
`.slice`, `.scope` or `.device` unit (systemd and generators name these at
runtime: `efi.mount`, `var-lib-vos.mount`, `var-log-journal.mount`,
`user-1000.slice`, ...); a unit or alias the base has (in
`usr/lib/systemd/<scope>` or `etc/systemd/<scope>`) by name or template, a
template the base has an instance of, a drop-in that is a symlink, or two
drop-ins of the same name for one unit in directories whose order systemd
leaves open (an instance's hides its template's); ships a system unit that
runs commands (a service, or a socket with `Exec*=` commands) whose last
`TimeoutStartSec=` or `TimeoutSec=` (only `TimeoutSec=` in `[Socket]`) is not
a finite one set by a drop-in of its own; has a unit or drop-in whose
`[Unit]` `Before=`, `Conflicts=` (except `shutdown.target`, which default
dependencies add anyway), `OnFailure=`, `OnSuccess=`, `PropagatesStopTo=`,
`PropagatesReloadTo=`, `Upholds=` or `JoinsNamespaceOf=` names a unit of the
base (of its scope, by name or template), one of those runtime types, or a
name with a specifier outside its instance (`PartOf=` and
`StopPropagatedFrom=` may name a unit of the base or a runtime type, and
`BindsTo=` too unless it is a system-state unit or a name with a specifier:
they only make the extension's own unit follow it); a `.upholds` entry for
such a unit; a timer, path or socket that may start one (every non-empty
`Unit=` or `Service=`, although systemd keeps a timer's or path's first and a
socket's last, and always the service of its own name, a template's with
`Accept=yes`, which systemd uses when it ignores them all); a `FailureAction=`,
`SuccessAction=`, `StartLimitAction=` or `JobTimeoutAction=` other than
`none` (in any section: `[Service]` still reads the old `FailureAction=` and
`StartLimitAction=`); a `[Unit]` `OnFailureJobMode=` or `OnSuccessJobMode=`
of `isolate` or `flush` (they stop or cancel other units' jobs),
`OnFailureIsolate=yes` or `AllowIsolate=yes`; a `[Unit]` `Wants=`,
`Requires=`, `Requisite=`, `Upholds=` or `BindsTo=` (or the old `BindTo=`,
`RequiresOverridable=`, `RequisiteOverridable=`), or a `.wants`, `.requires`
or `.upholds` entry, that names a unit changing the system's state (the
`reboot`, `poweroff`, `halt`, `kexec`, `soft-reboot`, `exit`, `emergency`,
`rescue`, `shutdown`, `final`, `ctrl-alt-del`, `sleep`, `suspend`,
`hibernate`, `hybrid-sleep` and `suspend-then-hibernate` targets,
`systemd-{reboot,poweroff,halt,kexec,soft-reboot,suspend,hibernate,hybrid-sleep,suspend-then-hibernate,exit}.service`,
`emergency.service` and `rescue.service`), also through an alias the base
has (`runlevel6.target`), or a name with a specifier outside its instance;
or drop-ins and
`.wants`/`.requires`/`.upholds` for a unit it does not ship (a unit's drop-ins
are those of `<unit>.d/*.conf`, its template's and its aliases', merged by
file name before these checks); or has an ELF (outside
`elf_exempt`) with a `DT_NEEDED` that resolves nowhere: not through its
`DT_RUNPATH` (else `DT_RPATH`, with `$ORIGIN`) in the image or the base, not
in the loader's default directories (`usr/lib` and `usr/lib/x86_64-linux-gnu`,
or `usr/lib32` for 32-bit) of the image or the base, and not in the base's
`ld.so.conf` directories (in the
base's `ld.so.cache`, which never lists the image's libraries). `vos ext
check-tree` also checks that `strip` paths are gone, that the `services` units
exist, and that `usr/lib/vos/ext/<id>/` holds the source descriptor, the
descriptor's exact `module_options` pairs and every `fetch` file. Its
`runs_as_root` is true when a system unit runs a command as root: a service,
or a socket with commands, without a `User=` other than root
and without `DynamicUser=yes`; a command prefixed `+`, `!` or `!!`; or
`PermissionsStartOnly=yes` with commands besides `ExecStart=`. It warns,
without failing, on `TAG+="uaccess"` (VaporOS has no seat), Python `.pth`
files under `usr/lib/python*` (they run code in every Python program), files
in `usr/share/mime/packages` or `usr/share/icons` (the base's caches do not
list them) and, on Linux, when it lacks `CAP_SYS_ADMIN` in the initial user
namespace, which hides `trusted.*` xattrs from it.

**Catalog** (`/usr/lib/vos/extensions.list`, in the image, so the read-only
slot is the trust anchor; `internal/extensions/catalog`):
```
# comment
dispatcher 1
ext <id> <sha256> <size> <fsverity> <core|-> [requires...]
```
`ext` lines come in dependency order; unknown line kinds are ignored.
`dispatcher` is the `vos ext launch` level the image's vos understands. The
build also ships every descriptor, with a `build` section it fills in
(`size`, `packages`, verified `permissions`, `runs_as_root`), as
`/usr/share/vos/extensions/<id>.json`. The build fails a catalog where two
extensions set Steam's default compatibility tool or force one on the same
app, or whose images could not all mount at once (a `lowerdir` over 3800
bytes).

**Manifest:** `manifest.json` gains `"extensions": {"<id>": {"name":
"ext-<id>.raw", "size", "sha256", "fsverity", "core"?, "requires"?, "key"?}}`
(optional; `schema` and `min_updater` stay 1, older updaters ignore it). `key`
is the build's input key: an image is rebuilt only when it changes. It is the
sha256 of the descriptor, `files/`, the resolved package files, the `fetch[]`
sha256s, the build scripts, the mkfs flags and the requirements' keys. Ids match
`^[a-z][a-z0-9-]{0,31}$` and are not `skip-once`, a word vosd's routes use
where an id goes (`/extensions/skip-once`), or `apps`, the Steam shortcut
owner built into `vos` (see Apps; the descriptor, the catalog and the
manifest all refuse both, `manifest.ValidExtensionID`); `requires` must
name extensions of the same manifest, without cycles. The OCI artifact
carries each image as a layer titled `ext-<id>.raw` (media type `application/vnd.vaporos.extension.v1.erofs`); http
and directory sources serve it by that name next to `manifest.json`.

**Store** (`/var/lib/vos/ext/`, root's):

| Path | What |
| --- | --- |
| `images/<sha256>.raw` | A sealed image: written to a temp file, fsynced, sha256-checked, closed, reopened read-only, `FS_IOC_ENABLE_VERITY` (sha256, 4096, no salt), `FS_IOC_MEASURE_VERITY` compared with the catalog, then renamed into place and the directory fsynced. A file under its final name is always sealed; one without fs-verity, or with another digest, is deleted and fetched again. `images/` is a real directory: vosd never uses a symlinked one (the initramfs takes it for missing) but replaces the link with a real directory (the parent fsynced), so its images are fetched again |
| `wanted` | the ids the user added, one per line (core ids are always wanted) |
| `sets/<n>/ids`, `sets/<n>/modprobe.conf`, `sets/<n>/tries` | one attempt at a set of extensions: ids (one per line, catalog order), the module options it sets (`options <module> <param>=<value>` lines, module and param `[A-Za-z0-9_-]+`, value `[0-9A-Za-z_x.-]+`; other lines are dropped), boots left to try it (one digit; anything else reads as 0). `<n>` is a decimal number that is never used twice: the larger of `sets/.next` and one more than any set in `sets/` or named by a link or the boot report. Written into `sets/.tmp-<n>`, fsynced, renamed |
| `sets/.next` | the high-water mark: the next set number (one decimal line), written atomically after each new set is renamed into place and never lowered; anything else reads as 0 |
| `enabled`, `pending` | symlinks `sets/<n>` (relative): the last good set, and the set on trial. Renaming `pending` into place is the commit of a change |
| `proven` | `<id> <fsverity>` lines: images that passed a boot, pruned by GC |
| `failed` | `<fingerprint>` lines: sets whose trial failed. The fingerprint is the hex sha256 of the set's sorted, unique `<id> <fsverity>` lines (digests from the booted catalog) followed by its sorted, unique option lines, each ending in `\n` |
| `skip-once` | present: the next boot mounts no extension, then the initramfs removes it (vosd writes it for POST `/extensions/skip-once` and removes it for DELETE) |
| `slots/<a\|b>.json` | `{"version","extensions":{...manifest extensions...}}`: the catalog of each slot's image, from its signed manifest (`vos update` writes the idle slot's at Write order 1, the installer `a.json` through `vos ext fetch --seed`), or, for the booted slot, from the booted catalog (vosd) |
| `settings/<id>.json` | the extension's settings (never in config.json): one JSON object of its descriptor's setting keys, written whole (temp + rename) when it is added and on each change. A key missing, or with a value its setting does not take, reads as the default: the descriptor's `default` when the setting takes it, else `false`, the first choice, or `""` (no drive picked yet); a disk setting's `/state` (the system drive's folder earlier control centers offered) reads as `/var`. Purging the extension deletes it |
| `settings/<id>.installed` | present: the extension's helper finished its `Install` and no `Remove` came after (see Control center) |
| `steam.json` | what the mounted extensions want in Steam, written by vosd for `vos steam prepare` (see Steam) |
| `steam-owned.json` | `{"ids":["<id>",...]}` (sorted, at most 256): every extension that was wanted (with core and requirements) or mounted on this box at some point, so the only ones that may have set something in Steam (`release`, see Steam). vosd adds to it (atomically, before it writes `steam.json`) and never removes from it; ids that are not extension ids are dropped when read, and a file that cannot be read counts as empty |
| `ports` | `<proto> <port>` lines (`tcp` or `udp`, 1024-65535, sorted, each once), `tcp <port> upstream <upstream port>` for a `proxied` one (its `upstream`'s port on 127.0.0.1, which only root may connect to; see Firewall): the descriptors' `network.ports` of the extensions this boot mounted that `wanted` ∪ core (with their requirements) still wants, never a reserved port (47990, 31911; see Firewall), also not as an upstream. vosd writes it (0644, atomically) at start, after every reconcile and when the control center adds or removes an extension, only when its bytes change, and then reloads `vos-firewall.service` (a reload that failed is tried again at the next of those moments). A missing file opens nothing, as an empty one (see Firewall) |
| `autorestart.json` | `{"restarts":[{"at","set","fingerprint","version"}]}`: the auto-restarts vosd made (RFC 3339 UTC; the pending set's number and fingerprint; the VaporOS version it restarted from), the last 32, written atomically. A file that cannot be read counts as empty |
| `data/<id>/` | its `system` data area (`home` ones are in `/var/home/vapor/.local/share/vaporos/ext/<id>/`, `library` ones in `<library>/VaporOS/<id>`). A purge moves the system and home areas to `.trash-<id>-<n>` beside them before it deletes them (see Control center) |

Images are sealed without the lock (a final name is always sealed), and may
be fetched before the `wanted`, set or slot file that keeps them, so GC
leaves an image, sealed or temp (`images/.tmp-*`), alone for an hour after
its last write (mtime). An image is fetched only while it fits on the data
partition with 2 GiB to spare (checked before its download starts).
`/run/vos/ext.lock` (flock) serialises every write to
`wanted`, the sets, `enabled`, `pending`, `proven`, `failed` and the store's
garbage collection. The slot files are written under the update lock and
ext.lock. Lock order: the update lock, then ext.lock; whoever holds ext.lock
waits for the update lock only for a bounded time. GC (one run, which reads
the slot files under ext.lock) keeps the images that
`wanted` ∪ core resolve to in the booted catalog and in both slot files, and
those mounted this boot; the sets that `enabled`, `pending` or the boot report
name; and the `proven` lines whose pair the booted catalog or a slot file
lists or this boot mounted: every run prunes `proven`. vos reads the line files (`wanted`, `proven`,
`failed`, a set's files) whole or not at all: one over 1 MiB is an error, and
a line of 4 KiB or more (longer than any valid one) is skipped. Two writers
of `proven` read it whatever its size: GC, which rewrites it without the
lines it drops (those too long included), and recording a good boot, which
rewrites one over 1 MiB from its valid lines (from the new ones alone if
those do not fit either).

**Boot** (the initramfs hook, after `/state`, `/var` and `/etc` are mounted;
never in live mode; never `vos_die`):
1. Before mounting vos_data (after e2fsck), it loads ext4 (`modprobe -q ext4`)
   and, only if the running kernel's ext4 has verity
   (`/sys/fs/ext4/features/verity`), sets the ext4 `verity` feature if missing
   (`tune2fs -O verity`). A kernel without it, or a failure (no `tune2fs`
   included), is reason `no-verity`, nothing more.
2. It picks the set: nothing with `vos.ext=0` or `skip-once` (removed first,
   whichever applies); else, while systemd-boot counts this boot
   (`LoaderBootCountPath-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f` in efivars: an OS
   trial), `enabled` at the booted catalog's digests, with `pending` left for
   later; else `pending` if its `tries` > 0 (decremented, temp + rename + sync,
   before anything mounts; if that fails, `enabled`); else `enabled`, mounting
   only images whose `<id> <fsverity>` line is in `proven`. A link counts only
   as exactly `sets/<n>` (`<n>` of 1 to 9 digits, no leading zero), resolved in
   the store on vos_data, to a set directory with an `ids` file, none of the
   store, `sets/`, the set and `ids` a symlink. Every other file the hook reads
   in the store (`tries`, `modprobe.conf`, `proven`, the images) counts only
   as a regular file, never through a symlink; `tries` other than one digit
   is 0, and a `tries.new` left over is removed before the new one is
   written. With no set to use, nothing mounts and the mode stays `enabled`
   (or `os-trial`) with reason `no-set`.
3. For each id of the set in catalog order (lines of `ids` that are not ids
   are ignored), the first check that fails is the skip reason: a requirement
   that did not mount (`requires`, also when it is not in the set),
   `images/<sha256>.raw` missing, a symlink or in an `images/` that is a
   symlink (`missing`) or of another size (`size`), not in `proven` (`unproven`, `enabled` mode only), `fsverity
   measure` other than the catalog (`fsverity`), `mount -t erofs -o ro` failing, also through
   `losetup -r` (`mount`), no `usr/` directory (`no-usr`, unmounted). Ids the
   catalog does not list follow as `not-in-catalog`; an `ext` line whose
   sha256 or fsverity is not 64 lowercase hex digits, or whose size is not a
   decimal number, lists nothing. Each image mounts at the next
   `/run/vos/x/<n>` (n = 1, 2, ...).
4. With at least one mounted, `/usr` becomes `overlay -o ro,lowerdir=/run/vos/x/<k>/usr:...:<root>/usr`
   (no upper; mounted with `LIBMOUNT_FORCE_MOUNT2=always`), the images in
   reverse catalog order, so an extension sits above those it requires. If
   that fails, every image is unmounted and skipped as `overlay`.
5. `/run/modprobe.d/vos-ext.conf` gets the set's `modprobe.conf` lines that are
   exactly `options <module> <param>=<value>` (module and param of
   `[0-9A-Za-z_-]`, value of `[0-9A-Za-z_x.-]`, one param per line) and whose
   `<module> <param>` is a line of a mounted image's
   `usr/lib/vos/ext/<id>/module-options`. Nothing is written without one.
6. It writes `/run/vos/extensions.json`, one line of compact JSON:
   `{"mode":"pending|enabled|os-trial|off","set":"<n>","tries_left":N,"reason":"...","mounted":[{"id","sha256","fsverity"}],"skipped":[{"id","reason"}]}`.
   `set` is empty when none is used; `tries_left` is what the pending set has
   left after this boot (0 in other modes); `reason` is zero or more of
   `cmdline` (`vos.ext=0`), `skip-once`, `no-set`, `tries-used` (`pending` had
   no tries left), `tries-write` (its tries could not be written) and
   `no-verity`, space-separated; `mode` is `off` with `cmdline` or
   `skip-once`. Skip reasons: `requires`, `not-in-catalog`, `missing`, `size`,
   `fsverity`, `unproven`, `mount`, `no-usr`, `overlay`. A missing file reads
   as mode `off` with reason `no-report` (vos's own token). Readers test for a
   token, never compare the whole `reason`. Everything at runtime (generator,
   Steam settings, the control center) follows this file, not intent. The same
   goes to the serial console as one line (see "Serial lines").
7. On a trial boot it arms a hardware watchdog (see Trial and promotion).

**Trial and promotion:** a boot in mode `pending` is an extension trial. `vos
health` treats it like a counted boot with a fallback: a failure exits 1 (so
`FailureAction=reboot` tries again and, once the tries are used up, the next
boot uses `enabled`), and `vos.health.fail=1` applies. On success, under the
lock: every mounted `id fsverity` is added to `proven` (also on an OS trial);
then, even when `proven` could not be written, if `pending` still points at the booted set and every id of the set
mounted or was skipped as `not-in-catalog`, `enabled` is replaced by that set
(rename, directory fsync) and `pending` removed. A set the user no longer
wants is never promoted: reconcile removes or replaces such a `pending`, also
on its own trial, and a promoter that knows the desired set's fingerprint
promotes only when what booted has it, or the trial set's own while
reconcile keeps that set because the desired set only adds to it (see
Reconcile, below rule 6). On trial boots (mode `pending`, or any
boot systemd-boot counts, also with `vos.ext=0` or `skip-once`) the generator
gives `vos-health.service` a drop-in with `JobTimeoutSec=10min` and
`JobTimeoutAction=reboot-force` (see Units).

A trial that hangs the kernel or PID 1 must still reboot, so it uses up a try.
CachyOS blacklists the hardware watchdog drivers, which only stops their
aliases, so on trial boots (mode `pending`, or any boot systemd-boot counts,
also with `vos.ext=0` or `skip-once`) the initramfs, after the report, loads
them by name (`modprobe -q` `sp5100_tco`, `iTCO_wdt` and `wdat_wdt`, carried
in the initramfs where the kernel has them; the build fails an initramfs
without `modprobe` or without any of the three) and writes
`/run/systemd/system.conf.d/50-vos-trial.conf` (`[Manager]`
`RuntimeWatchdogSec=60s`), which PID 1 reads when it starts. Other boots load
no watchdog driver and leave `RuntimeWatchdogSec` as CachyOS ships it.

**Reconcile** (vosd, at start and after every change, under the lock): the
desired set is `wanted` ∪ core, with their requirements, as the booted catalog
lists them, plus the module options their settings render. Additions are
limited to images sealed in the store: an id whose image is missing stays in
the desired set only if it, or an id that requires it, mounted this boot or is
in the booted or the `enabled` set (a missing image never shrinks the set).
What booted is the mounted ids and digests with the booted set's options; a
boot that mounted nothing on purpose (mode `off`, or no report) counts as
`enabled` at the booted catalog's digests. Then, the first that applies:
1. A `pending` outside its own trial that names the booted or the `enabled`
   set (a promotion cut short) is removed, never failed.
2. A `pending` with `tries` 0 that this boot did not use moves to `failed`
   (fingerprint at the booted catalog's digests). It is only removed on an OS
   trial (its trials ran at the old image's digests, and the desired set gets
   a trial of its own at the new ones) and when the image of an id of it that
   the booted catalog lists is not sealed now (its trials could not mount it;
   reconcile proposes it again once the image is there).
3. Desired equal to what booted: no `pending`, unless this boot is that
   `pending` set's trial and the set booted whole (every id mounted or skipped
   as `not-in-catalog`), which `vos health` promotes.
4. Equal to `pending` (ids and options): left alone.
5. Its fingerprint in `failed`: not proposed, and a `pending` is removed (the
   extension needs attention; "Try again" removes the fingerprint).
6. Otherwise a new set becomes `pending` with `tries` 2.

Rules 5 and 6 wait while this boot is the trial of the `pending` set, that
set booted whole (every id the booted catalog lists mounted, with the
options its ids' settings render now) and the desired set only adds to it
(it holds every id of the set the booted catalog lists): `pending` is kept,
so `vos health` promotes it and the box has it to fall back on (an install's
seeded core set among them), and the pass after the promotion acts.

After a removal (1, 2, 3 or 5) reconcile runs again. A restart is needed (to
try `pending`) only while `pending` has tries left, this boot is neither its
trial nor one with reason `cmdline`, `skip-once`, `tries-write` or `no-report`
(after those the next boot would not try it either), and every image it names
is sealed.

**vosd** (installed systems only; `internal/extensions`). At start it removes
the temp files of downloads that stopped (`images/.tmp-*` untouched for an
hour). It reconciles at start, whenever a change asks
for it (wanted, a setting, the store), and, while something is left that a
later reconcile could do (an image it could fetch still missing, a slot file
or a reconcile that failed, a trial `vos health` has not passed yet), again
after 1 minute, doubling up to every 30 minutes. One reconcile:
1. writes `slots/<booted>.json` from the booted catalog (each `name`
   `ext-<id>.raw`), under the update lock (waiting at most 10 s) and then the
   lock, unless the file already lists the same images for the booted version;
2. under the lock, when this boot is the trial of the set `pending` still
   names and `/run/vos/ext-trial-ok` names it too (`vos health` passed it but
   may not have recorded it), first records the boot as `vos health` does
   (the mounted images proven, best effort: a failure is logged and the
   pass goes on), promoting only when what booted is the desired set, or
   the trial set itself while rules 5 and 6 wait for it (a promotion that
   fails and leaves `pending` naming the set ends the pass); then applies what
   rules 1 and 2 say (a `pending` left over or out of tries), and nothing
   else: a `pending` whose image is still to come is not removed for it;
3. without the lock, fetches and seals the plan's missing images for the
   booted version;
4. under the lock, plans again and acts in full (fail, clear, propose, keep or
   blocked, as above), planning again after each write;
5. fetches, best effort, the images `wanted` ∪ core need in the other slot
   file's version, when it names another;
6. runs GC, unless a slot file cannot be read.

Images come from `config.update.source` at the version: a registry at the tag
`<version>` (any tag in the source is replaced), by layer title, and when the
registry answered otherwise (no such tag or layer, other bytes), as the blob
by digest, which still works once the tag is gone or moved; an HTTP or
directory source by name. A network failure (one the download gave up on), a
failed write to the disk or a failed seal is never followed by the blob.
Before its first download, a reconcile asks the source for its manifest: a
source it cannot reach, or that stops answering during a download, is asked
for nothing else in that reconcile (only a registry or an HTTP(S) source
stops answering: a file of a directory source that ends early fails that
image alone). A source that served other bytes for an
image is not asked for it again until a reconcile is asked for; an image that
does not fit (2 GiB to spare, also a disk that filled up during its download
or its seal: the fsync, close and rename, or the Merkle tree fs-verity writes)
is not fetched again until more space is free or a reconcile is asked for, and
its card says so; on a disk that cannot seal (boot reason `no-verity`, or a
seal refused as unsupported) nothing is fetched until the next boot. Once per
boot, after the first reconcile and beside the later ones, vosd reads every
mounted image through at idle I/O priority
(`ioprio_set`, class idle). A read that fails with `EIO` (fs-verity checks
every block) or bytes whose size or sha256 are not the booted catalog's delete
the image, at most once per digest per boot, and a reconcile follows that
fetches it again: the desired set keeps it meanwhile, so the next boot mounts
the new copy. A missing file is not damage. Idle shutdown counts as busy
(`adding an extension`) a download from its first bytes until it and its seal
end, unless no bytes came for 2 minutes, the re-read, and every helper call
(`Install`, `Remove`, an action, `PasswordChanged`; see Control center); and, with its own
reason, a helper's own work while the helper says so (`Busier`; TruckersMP's
sync: `updating TruckersMP`). vosd reads the shipped descriptors every few
seconds (the ports, the control center's document, `steam.json`), and logs
one it cannot read once per state of its file (path, size and mtime) and
error.

**Install** (the `configure` step, after slot a is written and the target is
mounted): the installer runs the new image's own
`<target>/usr/bin/vos ext fetch --state-dir <target>/var/lib/vos --from SRC --version <ver> --seed`
(plus `--repair` on a repair), which seals the image's core extensions into
the new system's store as the `pending` set (tries 2): the first boot is an
extension trial that `vos health` proves and promotes, and a new install has
no `enabled` before that. A repair tries core only; the rest of `wanted`
(kept, its images fetched too) vosd proposes through a trial of its own
once the core set's trial is promoted. SRC
is the install's source (a directory, http(s) or a registry, which the
command asks at the tag `<ver>`), or for the live medium (which carries no
extension images) the new system's `config.update.source`. It is best effort
and capped at 20 minutes: a failure is logged, and vosd fetches what is
missing once the system runs. Its progress lines (bytes of the whole run)
show as `configure`: the first one, then whenever the percent moves, at least
once a second while bytes come in, and the last. Before it runs, a repair
removes `slots/b.json` (slot b was wiped), `enabled`, `pending` and `failed`,
and keeps `wanted`: a repair that cannot run the command (offline) boots
without extensions rather than with the old set, and vosd proposes the wanted
ones through a trial once it can.

**Steam** (installed systems only; `vos steam prepare` is
`internal/steamprep`, vosd's side `internal/extensions`; the files' formats
are Steam's). Extensions, and Apps (see Apps), change Steam's own files
only through `vos steam prepare`, which runs as `vapor` while Steam is
down: before every start of Steam and after every stop. vosd says what is
wanted and reads what was done; it never edits those files for an extension (it
only starts prepare as `vapor`, see `dispatcher` and *Going back*). Two
exceptions, neither an extension's: vosd changes Steam's display scale
(gamepadui's scale factor and its automatic switch) and Steam's idle
sleep (its two idle suspend settings, kept at "Never") while Steam runs,
and only through Steam itself, over Steam's debugger as root (see Units,
Display policy, *Scaling* and *Steam's sleep*). Steam then saves the
values in its own files as it saves a change made in its settings; vosd
never edits `config.vdf` or any other file of Steam's for them.

*Desired state,* `/var/lib/vos/ext/steam.json` (root's, 0644), written by
vosd atomically and only when its bytes change: at start before its first
reconcile, after every reconcile, when the control center adds or
removes an extension, changes its settings or runs one of its actions,
when Apps adds, renames or removes an app or adds one to Steam again (see
Apps), when what the other slot boots may have changed (a stage of vosd's once it
recorded the idle slot's `slots/<slot>.json`, and again when that stage
ends; a rollback; an activation, before its restart), and about once a
minute (which also catches `vos update` and `vos rollback` run from a
shell). The minute's check, the launch messages and the account check run
on their own in vosd, apart from the reconciles. When the file changes
in more than `owners`, vosd asks for a Steam restart (see Units, Display
policy), as a person's request when the change is one a person made in
Apps. That flag reaches whichever write carries the person's change: when
another sync (the minute's, a reconcile) already wrote it, the person's
sync finds nothing to write and marks the pending restart as a person's
(`display.Manager.PromoteSteam`, which asks nothing when none is pending),
and when the person's sync fails, the next sync asks as theirs. A change of
`owners` alone (adding or removing an extension that
sets nothing in Steam, such as CoolerControl, or a boot that no longer
mounts one) is written and restarts nothing: `owners` only decide which
shortcuts prepare removes, and prepare runs at the next Steam start
anyway. Nor does the first `complete` written over a file from before it
existed (an update to a release with Apps: that prepare had no apps' tiles
for it to govern). A file that cannot be read or parsed counts as changed.
```json
{"set":"<n>","dispatcher":true,"default_compat_tool":"proton-cachyos-slr",
 "apps":[{"app":227300,"compat_tool":"proton-cachyos-slr","hooks":["truckersmp"],"beta":{"branch":"temporary_1_61","request":"<id>"}}],
 "shortcuts":[{"owner":"star-citizen","key":"launcher","name":"Star Citizen","exe":"/var/mnt/<label>/VaporOS/star-citizen/installer/<file>","start_dir":"/var/mnt/<label>/VaporOS/star-citizen","compat_tool":"proton-cachyos-slr","art":""},
              {"owner":"truckersmp","key":"ets2","name":"TruckersMP (ETS2)","exe":"/usr/bin/vos","start_dir":"/var/home/vapor/.local/share/vaporos/ext/truckersmp","args":["ext","truckersmp","mp","ets2"],"compat_tool":"","art":""},
              {"owner":"apps","key":"aq3x7kd2mwp","name":"Heroes of Might and Magic 3","exe":"/var/mnt/<label>/VaporOS/apps/aq3x7kd2mwp/.vaporos/start","start_dir":"/var/mnt/<label>/VaporOS/apps/aq3x7kd2mwp","compat_tool":"proton-cachyos-slr","art":""}],
 "release":[{"app":227300}],
 "owners":["apps","proton","star-citizen","truckersmp"],
 "complete":["apps"]}
```
- `set`: the boot report's `set` (`""` when it has none). prepare applies
  the file only while it names this boot's set, and otherwise changes
  nothing (vosd writes it anew and restarts Steam).
- Only extensions this boot mounted contribute (`owners`, `complete` and
  the apps' shortcuts aside), and of those only the ones
  `wanted` ∪ core (with their requirements, in the booted catalog) still
  wants, so one removed until the restart drops out at once: each from its
  shipped descriptor and its helper's `SteamParts` (settings from
  `settings/<id>.json` over the descriptor's defaults). A tool
  (`default_compat_tool`, `compat_tool`) is named only when
  `/usr/share/steam/compatibilitytools.d/<tool>/compatibilitytool.vdf`
  exists, and is `""` otherwise.
- `default_compat_tool`: the `steam.default_compat_tool` of the first
  mounted core extension that has one. prepare sets it as `"0"` and copies
  it onto the games where Valve's own pick would beat `"0"` (step 5.1).
- `apps`: one entry per app id. `compat_tool` is `steam.compat_tool` of the
  extension whose `steam.force_compat_tool` lists the app; `hooks` are the
  extensions whose `steam.hooks` name it, in catalog order; `beta` is the
  request a helper's `SteamParts.Beta` makes, `null` when none does:
  `branch` the branch to switch to (`""` the public branch) and `request`
  the helper's id for this request (`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`),
  the same while the request stands and new only for a new switch (a
  helper's `Steam` gives the same parts for the same state, so steam.json
  changes only when something did). prepare applies
  each id once (step 5.5), so a branch the user picks in Steam afterwards
  stays theirs until the helper makes a request with a new id. A request
  vosd would not take (a branch or id of another form, app 0) is left out,
  with a log line.
- `shortcuts`: each descriptor `steam.shortcuts` entry whose helper's
  `SteamParts.Shortcuts` gives it a target (`exe`, `start_dir`: canonical
  absolute paths; one without a target yet is left out; `args`, omitted
  when there are none: up to 16 words of `[A-Za-z0-9._/:=+-]`, at most 128
  characters each, else the shortcut is left out), with `compat_tool`
  the extension's `steam.compat_tool` when the shortcut sets `compat_tool`,
  and `art` its `art` directory in the mounted image
  (`/usr/lib/vos/ext/<owner>/<art>`) when that directory exists, else `""`.
  After the extensions' come the apps' (owner `apps`, in the order Apps
  added them, apps.json's, so a new app never takes an older one's
  Moonlight name; see Apps), one per app apps.json records, from its creation on, whatever its
  state: `{"owner":"apps","key":<its key>,"name":<its name>,"exe":"<root>/.vaporos/start","start_dir":"<root>","compat_tool":<default_compat_tool>,"art":""}`,
  never with `args`. vosd lists only an app whose entry prepare would take
  (key, name and paths as below). What the tile starts (an app's phase,
  program, folder and arguments) is never in `steam.json`, so choosing
  it restarts nothing. While `default_compat_tool` is `""` (CachyOS Proton
  is not mounted: `vos.ext=0`, a boot without extensions, a trial that fell
  back) no app is listed and `complete` lacks `apps`, so prepare keeps the
  tiles and their mappings as they are (`owners` holds `apps`; step 5.3):
  listing them with no tool would hand their forced mappings back.
- `release`: apps a removed extension used to force: those the shipped
  descriptors of the catalog's extensions no longer wanted force, of the
  extensions `steam-owned.json` lists (once wanted or mounted on this box,
  so one never added releases nothing), unless a listed extension forces
  them (empty while `wanted` cannot be read). prepare hands over only the
  mappings its record owns: such a mapping stays, and VaporOS no longer
  owns it; an app whose mapping VaporOS does not own is left alone.
- `owners`: the shortcut owners whose shortcuts stay while this boot
  lists none of theirs, sorted: `wanted` as it is (ids the booted catalog
  lacks included), `wanted` ∪ core with their requirements in the booted
  catalog, every id this boot mounted (one removed stays until the boot
  that no longer mounts it), and `apps`, always, so the apps' tiles stay
  while `complete` lacks it (no CachyOS Proton, an apps.json that cannot be
  read). `null` only while `wanted` cannot be read, and then prepare
  removes no shortcut of an owner `complete` lacks (step 5.3).
- `complete`: the shortcut owners whose shortcuts `steam.json` lists in
  full, sorted (`[]` when none): `["apps"]` when apps.json could be read (a
  missing file counts as empty) and `default_compat_tool` is not `""`.
  prepare removes such an owner's shortcut that `steam.json` does not
  list, whatever `owners` and the other entries say (step 5.3). Never an
  extension's id: those go by `owners`.
- `dispatcher`: true only when every VaporOS the box can boot has
  `vos ext launch`: the booted catalog has `dispatcher` 1 or more, and the
  other slot has no boot entry, or its `slots/<other>.json` is for its
  entry's version and lists extensions (only updaters that know extensions
  write slot files, images built before extensions list none, and every
  image built with them has the dispatcher). The minute's check does not
  read the ESP each time: vosd reads the other slot's entry again only
  when `slots/<other>.json` or `update-state.json` changed (size or
  mtime; a stage writes both around its change of the entries, also
  from a shell), 30 minutes after the last reading, and when its own
  update service changed the slots. An ESP that cannot be read keeps
  `dispatcher` as `steam.json` has it, and a second failed read in a row
  makes it false. While it is false no launch options are wrapped, and
  those that were are unwrapped, so no app's launch hook runs (shortcuts
  keep the dispatcher and their hooks): the cards of the extensions with
  hooks say so (see Control center), and TruckersMP's `mp` refuses (see
  TruckersMP). A box updated from an image built before extensions is in
  that state until the update after it; once it turns true, the launch
  options are wrapped only at the next prepare, and `mp` refuses until
  prepare's record shows that (see TruckersMP). So staging an image built
  before extensions (a downgrade) turns it false at once, and the next prepare
  unwraps them before that image can boot: the Steam restart that follows
  (at the next quiet moment), or gamescope's stop
  (`ExecStopPost=-/usr/bin/vos steam prepare`, at shutdown too). VaporOS's
  compatibility tool mappings and its shortcuts' `vos ext launch` stay
  until vosd's own restart into that image takes them out (*Going
  back*). When it
  turns false (from true in the file it replaces), vosd looks at
  `vos-gamescope.service` every second for up to 30 s, until it settles.
  Inactive or failed, no stop or restart is coming (and a unit that was
  stopping may have run its prepare before the file changed), so vosd
  runs `vos steam prepare` as `vapor` (`runuser`, as it runs vapor's
  actions). Active, its own prepare (`ExecStartPre`) or the Steam
  restart covers it. Neither after 30 s, vosd runs nothing: the unit's
  next start or stop does. vosd logs prepare's own output, the last 10
  lines, each on one line and cut to 300 characters; the last says what
  prepare did or why it skipped (step 1).
- prepare ignores, with a log line, entries that are not well formed: ids
  and keys `^[a-z][a-z0-9-]{0,31}$`, tools, branches and branch request
  ids `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`, app ids above 0 and listed once,
  paths absolute and clean without `"`, `args` as vosd writes them, `art`
  under `/usr/lib/vos/ext/<owner>/`, `owners` and `complete` ids. A `beta` that is not such an object goes
  alone: the rest of its app applies, and that app's branch and its record
  are left as they are. An extension an ignored entry names still counts
  as named (step 5.3).

*prepare's record,* `/var/home/vapor/.local/state/vaporos/steam.json`
(vapor's, 0644), written only by `vos steam prepare`, atomically, right
after each of Steam's files it replaces. vosd reads it through gamerfs and
trusts it for display only (and for TruckersMP's `switch-branch`, whose
worst outcome from it is asking again, or not, for a branch VaporOS
already holds a game on). `vos ext truckersmp mp` reads it as `vapor` and
starts nothing until it shows the game's launch options wrapped (see
TruckersMP):
```json
{"fingerprint":"<hex>","vos":"<version>","accounts":["<accountid>"],
 "default":{"wrote":"proton-cachyos-slr","before":null,"suspended":false},
 "apps":{"227300":{"mapping":{"wrote":"proton-cachyos-slr","before":{"name":"proton_9","config":"","priority":"250"},"suspended":false},
                   "launch":{"<accountid>":{"wrote":"<launch options VaporOS wrote>","before":"<the user's>"}},
                   "beta":{"wrote":"temporary_1_61","before":"temporary_1_53","request":"<id>"}},
         "2483190":{"mapping":{"wrote":"proton-cachyos-slr","before":null,"suspended":false,"follows_default":true}},
         "1091500":{"mapping":{"wrote":"","before":null,"suspended":false,"follows_default":true,"declined":true}}},
 "shortcuts":{"<accountid>":{"star-citizen/launcher":{"appid":3799105208,"gameid":"16317032622456832000","deleted":false,
                                                     "art":{"3799105208p.png":{"size":123456,"mtime":1759400000000000000}}}}},
 "skipped":"","error":""}
```
- A mapping's `wrote` is the tool VaporOS wrote (`""`: it owns no entry),
  `before` the entry before it (`null`: none), and `suspended` that VaporOS
  put `before` back for now and still owns the entry (below). `apps` also
  holds the mappings of shortcut app ids. `follows_default` (omitted when
  false) marks a game's copy of the default, and `declined` (omitted when
  false, with `wrote` `""`) one the user removed in Steam (step 5.1).
- `launch.<accountid>` may instead be
  `{"wrote":"","before":"<the user's>","conflict":true}`: the user's
  options have several `%command%`, so they only lost any dispatcher
  tokens; the card says the extension needs attention.
- `beta.request`: the id of the request VaporOS applied (step 5.5).
- `shortcuts.<accountid>.<owner>/<key>.deleted`: the user removed a
  shortcut VaporOS added. It is not added again, and the card says so.
  `art` (omitted when empty): the grid files VaporOS wrote for the
  shortcut, by name, with their size and mtime (Unix nanoseconds) as it
  wrote them (step 4).
- `accounts`: the accounts in loginusers.vdf at the last run, one that
  skipped included (step 3); a run that cannot read loginusers.vdf keeps
  them as they were. vosd checks every 15 s and asks for a Steam
  restart when `~/.local/share/Steam/config/loginusers.vdf` lists an
  account that is missing here, once per such set of accounts (never
  without a record). Both sides count the same accounts (step 5.2:
  individual ones, never anonymous or id 0), by SteamID64 & 0xffffffff.
- `skipped`: why the last run changed nothing (step 3): `steam-running`,
  `no-steam-json`, `bad-steam-json` or `other-set`; `""` when it went ahead
  or found nothing to do.
- `error`: what failed, `; `-separated (a file that does not parse or could
  not be written, `out of time`), and `""` after a clean run.

*`vos steam prepare [--unwrap]`* (`ExecStartPre=-` and `ExecStopPost=-`
of `vos-gamescope.service`, vosd's run when `dispatcher` turns false, and
vosd's `--unwrap` in *Going back*):
1. As root it does nothing: it never writes vapor's files as root. It
   always exits 0 (2 on bad arguments) and logs to stderr (the journal).
   Its last line says how the run ended: `prepare: done…` with
   ` (dispatcher off)` or ` (--unwrap)`, ` with N error(s) (above)`, and
   the files of Steam's it changed (relative to Steam's directory, the
   first 4 named, then `and N more`) or `nothing needed changing`
   (`nothing changed since the last run` on the fingerprint's fast
   path); `prepare: skipped: …` with why it changed nothing (as root,
   `~/.steam/root` elsewhere, the Steam lock busy, no runtime directory
   for it, Steam running, no `steam.json`, one that cannot be read or
   does not parse, another set); or `prepare: stopped, out of time…`.
2. It has a 5 s budget on its own timer. The work stops between files at
   4.5 s and records where it stopped; the command returns at 5 s whatever
   a step is doing.
3. It changes nothing when `~/.steam/root` exists and does not resolve to
   `~/.local/share/Steam` (where vosd reads); when a `steam`, `steam.sh` or
   `steamwebhelper` process runs as vapor; when it cannot take the Steam
   lock in time; without `steam.json` (unless `--unwrap`); or when
   `steam.json`'s `set` is not the boot report's. The Steam lock
   (`internal/steamlock`) is flock(`LOCK_EX`) on
   `/run/user/1000/vos-steam.lock`, opened through gamerfs and made empty,
   `vapor`'s and 0600 when missing; prepare holds it for the whole run, and
   vosd's library registration while it edits Steam's library lists,
   waiting at most 2 s (see Paths, `steam-libraries.json`). All of these
   but `~/.steam/root` and the lock still write the record, so a skipped
   run does not make vosd restart Steam for the same accounts again:
   `skipped` (`steam-running`, `no-steam-json`, `bad-steam-json` for one
   that cannot be read or parsed, with the reason in `error`, `other-set`)
   and `accounts` as loginusers.vdf has them (unchanged when it cannot be
   read), the rest as it was. Without the lock another run may be writing
   the record, so that one writes nothing.
   Once it holds the lock and no Steam runs, before any check on
   `steam.json` and with `--unwrap` too, it adds each library queued in
   `/var/lib/vos/steam-libraries.json` (see Paths) whose `steamapps/` is
   there and that Steam's lists have no library at or inside, to
   `steamapps/libraryfolders.vdf` and, when it exists,
   `config/libraryfolders.vdf`, with the label and content id of the
   library's own `libraryfolder.vdf`, and logs `prepare: added <dir> to
   Steam's libraries`. Without `steamapps/libraryfolders.vdf` it adds
   nothing; a list that cannot be read or parsed is logged and left
   alone, and none of this goes into the record's `error`.
4. The fingerprint is the sha256 of `steam.json`'s bytes, the vos version,
   `--unwrap`, whether the boot report's mode is `off` (step 5.3),
   whether each tool `steam.json` names or VaporOS owns an entry
   for is installed, loginusers.vdf's bytes, and the size, mtime and mode of
   config.vdf, both libraryfolders.vdf (`steamapps/` and `config/`), appinfo.vdf, each
   library's `steamapps` directory (games come and go there), each account's localconfig.vdf
   and shortcuts.vdf and, in every library, the appmanifests of the apps a
   branch is asked or recorded for, and whether each library's `steamapps`
   is there (with such apps only). When it
   equals the record's and the record has no error, there is nothing to do
   (and `skipped` becomes `""`). A run that ends without an error records
   the fingerprint as it is after its writes; any other records `""`.
5. Then, in this order, it edits Steam's files without changing any other
   byte in them. Each file is replaced only when its bytes change,
   atomically (a temp file in its directory, fsync, rename, directory
   fsync) and with its mode kept. A file that does not parse, is larger
   than Steam's ever are (4 MiB; localconfig.vdf 64 MiB), or whose edited
   bytes would not parse again within that size, is not touched and goes
   into `error`. config.vdf and each account's localconfig.vdf and
   shortcuts.vdf are parsed once a run, and all their edits are made on
   that parse in one pass (an entry the same pass set and then removes
   is not written); an appmanifest gets one edit. Lookups follow
   Steam's on Linux: keys match in any case, the first of repeated keys
   counts, and an entry whose conditional is false on Linux (`[$WIN32]`,
   `[$WINDOWS]`, `[$OSX]`, `[$X360]`, `[$PS3]`, `[!$LINUX]`, `[!$POSIX]`,
   and `||`/`&&` of them) is not there, so it is neither read nor changed;
   a conditional stays with its entry. Taking an entry out from between two
   unquoted tokens leaves a space between them.
   1. **config.vdf**, `InstallConfigStore/Software/Valve/Steam/CompatToolMapping`.
      prepare never creates config.vdf, but Steam does on its first start,
      so `"0"` is set before anyone signs in. A missing `CompatToolMapping`
      block is added. Entries VaporOS writes are
      `{"name":<tool>,"config":"","priority":<p>}`.
      - `"0"`, every Windows game's default: `default_compat_tool` at 75,
        written only where `"0"` is missing or still holds the tool VaporOS
        last wrote. Any other value is the user's choice, and VaporOS stops
        owning it.
      - Each game's copy of the default, at 250 (`follows_default`), while
        `"0"` holds VaporOS's `default_compat_tool` once it is decided.
        Steam ranks Valve's own pick for a game above `"0"` (the runtime
        its Deck profile recommends, at 85, and the Steam Play manifest's
        per-game mappings), so `"0"` alone reaches only games Valve never
        tested. An installed app (an `appmanifest_<app>.acf` in a library)
        gets one when `appcache/appinfo.vdf` (versions 28 and 29) has its
        entry with `common/type` `game`, `demo`, `application` or `beta`
        and `common/steam_deck_compatibility/configuration/recommended_runtime`
        `proton-stable` or `proton-experimental` (both in any case), and
        the Steam Play manifest (app 891390, `extended/app_mappings`) maps
        no tool to it. A game Valve pins to one Proton (`proton-7.0-6`),
        maps in that manifest, runs natively or recommends nothing for
        keeps Valve's pick, or `"0"`; Steam passes the Deck profile's
        `proton_compat_config` whichever tool runs. Without appinfo.vdf,
        app 891390 in it or a game's entry, Valve's pick is not known:
        nothing new is written and the copies VaporOS has stay (a file of
        another version, or cut short, is logged and goes into no `error`).
        - A copy is written only where the game has no entry. Any entry is
          the user's, a forced none (`"name" ""`) and one that held the tool
          already included, as is whatever a copy becomes in Steam. A copy
          removed in Steam (Force unticked) while config.vdf has `"0"` is
          `declined` and not written again; one gone along with `"0"`
          (Steam's files reset) is written again.
        - A copy gets `before` back (none, in practice) once Valve's pick
          for its game no longer calls for one, and every copy does once
          `"0"` is the user's, which also forgets the declined ones. A
          game that is no longer installed keeps its copy, since its drive
          may only be away. While `"0"` is VaporOS's but not asked for, or
          its tool is missing, the copies are kept or suspended like any
          entry VaporOS owns (below). Apps `apps` forces a tool on,
          shortcuts and Steam's tool apps never get one, and an app whose
          forced mapping VaporOS owns keeps it.
      - Each app's `compat_tool` at 250, forced: written whatever the entry
        holds, its first value kept as `before`.
      - Each VaporOS shortcut's `compat_tool` at 250, under the app id it has
        in shortcuts.vdf (step 3).
      - Never Steam's tool apps (`steam.App.IsTool`), by id: Proton
        Experimental 1493710, Hotfix 2180100, 11.0 4628710, 10.0 3658110,
        9.0 2805730, 8.0 2348590, 7.0 1887720, 6.3 1580130, 5.13 1420170,
        5.0 1245040, 4.11 1113280, 4.2 1054830, 3.16 961940 and 3.7 858280,
        the Steam Linux Runtimes 1070560, 1391110, 1628350 and 4183110, the
        EAC and BattlEye runtimes 1826330 and 1161040, the redistributables
        228980; or by the name in the app's installed appmanifest (`Proton`,
        `Proton …`, `Steam Linux Runtime…`, `Steamworks Common
        Redistributables…`). Such an app is not mapped, wrapped or switched
        to a branch.
      - No dangling mappings: while the tool of an entry VaporOS owns is not
        installed (its compatibilitytool.vdf is missing), the entry holds
        `before` (deleted when `null` or when it names that missing tool)
        and is `suspended`. VaporOS keeps owning it, and whatever the entry
        becomes meanwhile counts as Steam's, not the user's. Once the tool
        is back and `steam.json` asks for it, VaporOS writes its value
        again, with what the entry held then as the new `before`.
      - An owned entry `steam.json` no longer asks for is kept as it is (and
        owned) while its tool is installed, as is the entry of a VaporOS
        shortcut that stays without being listed (step 3). A shortcut's
        entry goes with its shortcut, never while which shortcuts an
        account has is not known: its shortcuts.vdf or loginusers.vdf
        cannot be read, or the record holds shortcuts of an account this
        run does not plan (not in loginusers.vdf, or without its
        `config/` directory). A `release` app's entry stays and is no
        longer owned, unless `apps` still forces a tool on it.
      - An entry that already holds the tool `steam.json` asks for is taken
        as VaporOS's, with `before` `null`.
   2. **localconfig.vdf** of each account in loginusers.vdf (individual
      accounts, never an anonymous one or id 0; the account id is the
      SteamID64's low 32 bits),
      `userdata/<accountid>/config/localconfig.vdf`, skipped while it is
      missing: `UserLocalConfigStore/Software/Valve/Steam/apps/<app>/LaunchOptions`.
      With `dispatcher` true, each app with `hooks` is wrapped as below.
      Every other app that carries a dispatcher token, and every app while
      `dispatcher` is false, is unwrapped. A dispatcher token is
      `/usr/bin/vos ext launch --app <digits>` with the spaces and tabs
      after it, anywhere in the options, ending them or followed by a space,
      a tab or `%command%`. Wrapping and unwrapping first take every token
      out, whatever the app and the number of `%command%`. The user's
      options stay around the token; when they change them in Steam, the new
      ones, less the tokens, become `before`. Unwrapping options nobody
      changed since VaporOS wrote them gives back `before` exactly (with
      none, the key goes, and the app's block too when that leaves it
      empty); changed ones lose only the tokens.

      | User's launch options, less the tokens | Written as |
      | --- | --- |
      | none, or no `%command%` | `/usr/bin/vos ext launch --app N %command% <whole string>` |
      | one `%command%` | `<prefix>/usr/bin/vos ext launch --app N %command%<suffix>`, so wrapping is idempotent |
      | several `%command%` | without the tokens and otherwise left alone, recorded as `conflict` |
   3. **shortcuts.vdf** (binary) of each account that has a
      `userdata/<accountid>/config/` directory, made when missing and there
      is a shortcut to add. A VaporOS shortcut is the entry whose
      `LaunchOptions` carry
      `/usr/bin/vos ext launch --shortcut <owner>/<key> %command%` (after
      `--unwrap` took that off, the entry with the app id the record holds),
      never one matched by name. Its `LaunchOptions` are those words,
      then, when the shortcut has `args`, a space and the `args` joined by
      spaces (Steam passes them to `Exe` after `%command%`). For each
      shortcut in `steam.json`:
      - an existing one gets its `AppName`, `Exe` and `StartDir` (in double
        quotes, as Steam keeps them), those `LaunchOptions` and the tag
        `VaporOS`, and its `icon` when it has none (below); its other keys,
        tags and app id stay;
      - a missing one is added with the app id
        `crc32(IEEE, "<owner>/<key>") | 0x80000000` (stored as an int32),
        the overlay and desktop controller configuration allowed, the
        `icon` and the tags `["VaporOS"]`,
      - unless the record has it and the file existed: the user deleted it,
        so it is recorded as `deleted` and not added again. A missing
        shortcuts.vdf (Steam's data was reset) gets every shortcut again.

      The `icon` is the full path of the copy of the extension's `icon.png`
      in the account's grid (step 4), when its `art` has one.

      A VaporOS shortcut `steam.json` does not list is removed only when
      its extension is not in `owners` and `steam.json` names it nowhere
      else (in no shortcut and no `apps[].hooks`, entries prepare ignores
      included), or when its owner is in `complete`, which overrides both
      (and a `null` `owners`): listing any one app names `apps`, so without
      it no app's tile would ever go; never on a boot whose report has mode
      `off` (`vos.ext=0`, starting once without extensions), which says
      nothing about what stays, and otherwise never while `owners` is `null`
      or missing. Until
      then it stays as it is with its record, and its mapping is kept
      like an app's no longer asked for, so a run without it (a trial that
      fell back, a boot without extensions, an install with no target for
      it yet) neither removes it nor adds it again. A removed shortcut's
      record and mapping go (step 1) and its art (step 4); the record
      stays only when it says `deleted`: those always stay, so a shortcut
      the user deleted is not added again after its extension was away.
      The app id Steam keeps for each shortcut is read back into the
      record, with its game id `(appid << 32) | 0x02000000`, the one
      `steam://rungameid/<gameid>` takes.
   4. **Grid art:** for each VaporOS shortcut with `art`, the files that
      exist there are copied into `userdata/<accountid>/config/grid/` where
      the account has none yet, so art the user picked stays:
      `capsule.png` (the portrait capsule, 600×900) to `<appid>p.png`,
      `capsule-wide.png` (the wide capsule, 920×430) to `<appid>.png`,
      `hero.png` to `<appid>_hero.png`, `logo.png` to `<appid>_logo.png`
      and `icon.png` to `<appid>_icon.png`. Each file VaporOS writes goes
      into the shortcut's record with its size and mtime, and a removed
      shortcut takes along only those that still have both: art the user
      put in their place, or that VaporOS has no record of, stays.
   5. **appmanifest_\<app>.acf**, `AppState/UserConfig/BetaKey`, in the
      first library that has the manifest. An app that is not installed
      waits, and loses its branch record once no library has its
      manifest while every library's `steamapps` is there (a drive that
      is away may hold it) and every libraryfolders.vdf there is
      (`steamapps/` and `config/`) reads and parses (one that does not
      may list the library that holds it, and goes into `error`), so a
      reinstall gets the request that still stands, and a branch the
      user picked is never asked for again just because the list of
      libraries could not be read. Each `beta` request is applied once (`""` removes the key:
      the public branch) and its `request` recorded; while the record
      holds that id the manifest is left as it is, so a branch the user
      picks in Steam afterwards stays. `before` is the manifest's value
      when VaporOS first wrote one, or the user's when a new request comes
      after they changed it; a manifest that already asks for the branch
      with no record of VaporOS's is taken over with `before` `""`. A
      branch no longer asked for goes back to `before` if the manifest
      still asks for the one VaporOS wrote.
6. `--unwrap`, which vosd runs right before a restart or power off of its
   own that goes back to a VaporOS built before extensions (*Going back*;
   a plain run unwraps the launch options while `dispatcher` is false, and
   a shell runs it before any other boot of such a system), takes
   every dispatcher token out of every app's launch options (as above) and
   out of the VaporOS shortcuts' `LaunchOptions` (the shortcuts stay, with
   `%command%` and their `args`). Every CompatToolMapping entry VaporOS owns gets `before`
   back and is `suspended`; one the user changed is theirs for `"0"` and the
   games' copies of it, and stays as it is otherwise. Branches and art are left alone. The next run
   without `--unwrap` applies everything again.

*Going back* (`extensions.Service.GoingDown`): an image built before
extensions has neither `vos ext launch` nor VaporOS's compatibility tools
and runs no prepare, so Steam would keep `"0"` and the forced mappings on a
tool it lacks and start VaporOS's shortcuts through a command it lacks.
Right before every restart and power off vosd itself performs (POST
`/system/reboot`, `/system/poweroff` and `/update/activate`, the
auto-restart and idle shutdown), vosd reads the ESP's entries at that
moment (never an earlier reading; one that fails or takes over 5 s counts
as nothing to do). When the entry a restart starts (as GET `/update`
`next_boot` picks it: bootable first, then the newest version, a tie
keeping the running slot's) is the other slot's and that image has no
dispatcher (the `dispatcher` test: no `slots/<other>.json` for its entry's
version, or one that lists no extensions), vosd, in this order:
1. holds the display's units (`display.Manager.HoldUnits`, waiting at most
   5 s for a switch under way, else going on without): the display policy,
   sessions and Steam restarts start and stop no unit, since gamescope's
   start and stop would apply `steam.json` again;
2. stops `vos-gamescope.service` (`systemctl --user -M vapor@ stop`,
   within 30 s), so Steam writes its files and exits (its `ExecStopPost`
   prepare runs as usual);
3. runs `vos steam prepare --unwrap` as `vapor` (`runuser`, within 10 s)
   and logs its output as for the run when `dispatcher` turns false. It is
   the last prepare vosd runs: from step 1 on, the run when `dispatcher`
   turns false starts none, and one already running is waited for (within
   the same 10 s, else the unwrap is left out and the restart goes on);
4. restarts or powers off, whatever those steps did (POST `/system/*` and
   the auto-restart ask systemd within 30 s from here). The hold ends when
   that fails, else 2 minutes later should the PC still run; the display
   policy then starts gamescope again, whose prepare applies everything
   again.

Nothing changes while the box keeps running, nor when the restart starts
the running slot again (its first boot after an update too, a counted try
with tries left) or an image built with extensions. A restart or power off
from a shell (`vos update --reboot`, `systemctl reboot`) is not covered,
and neither are systemd's own restarts (a failed `vos health` on a counted
try, `FailureAction=reboot`, or a trial's `JobTimeoutAction=reboot-force`,
after which systemd-boot falls back to the other slot) or a power loss:
there, run `vos steam prepare --unwrap` as `vapor` with Steam stopped
first, or pick another Proton in Steam's settings. A
later VaporOS with extensions applies everything again at its first
prepare.

*Dispatcher messages:* `vos ext launch` (as vapor), and a helper's own
command that runs as vapor where nobody sees its output (`vos ext truckersmp
mp` and `handoff`), write a record of each refusal to
`$XDG_RUNTIME_DIR/vos/ext-messages/<unix nanoseconds>.json`
(`/run/user/<uid>` without an absolute `XDG_RUNTIME_DIR`;
`{"code":"<code>","id":"<extension id or apps>","key"?:"<shortcut key>","detail":"..."}`, a temp file
renamed, `detail` on one line and cut to 300 characters before it is
written, so any record fits the 4 KiB vosd reads; see Binary). The
dispatcher's codes are `not-mounted` and
`hook-failed`; a helper's command uses codes of its own
(`^[a-z][a-z0-9-]{0,31}$`) that its helper words (`MessageWords`, Go in
`vos`), and so does a launch hook whose error is a refusal with such a code
(`extensions.Refuse`), which the dispatcher records with that code instead of
`hook-failed`. Every 3 s vosd reads the ones in
`/run/user/1000/vos/ext-messages/` (names of 1 to 20 digits and `.json`,
read through gamerfs, at most 4 KiB each; of more than 5 at once only the
newest 5), deletes them all, logs each record's id, code and detail (on one
line, at most 300 characters) to the journal, and publishes its own words,
never the record's, as `system.message` `{"level":"warning","text","welcome":false}`
with `<name>` the shipped descriptor's name: for `not-mounted` "<name>
didn't start because its extension isn't active. Open Extensions in VaporOS
to check it.", for `hook-failed` "<name> couldn't start the game. Try
again, or check its card in Extensions." (without a shipped descriptor: "A
game didn't start because its extension isn't active. Open Extensions in
VaporOS to check it." and "An extension couldn't start the game. Try again,
or check Extensions in VaporOS."), and for a helper's code the sentence its
helper has for it. For the built-in owner `apps` the sentence is Apps' for
its code, with the name and the drive of the app whose key is the record's
`key`, read from apps.json (see Apps, *Launch hook*), never from the
record; once no app has that key, any code reads as `app-removed`. A
file that is not such a record (an unknown code, one the extension's
helper has no words for, an id that is neither an extension id nor
`apps`, a `key` that is not a shortcut key) is deleted unread.

**Control center** (vosd, installed systems only; the `/extensions` routes in
HTTP API). GET `/extensions` lists the booted catalog's extensions in its
order, then the wanted ids it lacks, each card from the shipped descriptor:
`permissions` and `runs_as_root` are what the build verified (its `build`
section; none without one), never the descriptor's own words; `size` is the
image's (the catalog's); `web` is the descriptor's web UI, listed whether or
not it runs (vosd serves it only while the extension is mounted, still
wanted and its services run; see HTTP API, Extension web UIs), and
`web_running` whether vosd serves its port now; `status`
is its helper's lines (`tone` `warning` or `error`, or none), after a line
of vosd's own while `steam.json` reads and has `dispatcher` false, for an
extension this boot mounted that is wanted or core (or required by one)
and hooks an app (its descriptor's `steam.hooks` names one, or
`steam.json`'s `apps[].hooks` names it): "Starting games with <name> works
after the next VaporOS update. Until then, they start without it."
(`warning`; its hooks do not run, see Steam); `requires` its
direct requirements; `required_by` the wanted or core extensions that
require it, directly or not; `needs_password` whether adding it takes the
admin password again (it, or a requirement not wanted or core yet, directly
or not, runs as root or sets kernel module options); `module_options`
whether it can set kernel module options (its descriptor lists
`module_options`), a setting's `needs_password` whether changing it
takes the admin password (a `module_options` entry names it) and its
`required` whether it is a drive the extension cannot do without (its
descriptor says so; adding the extension asks for it, and its `value` ""
means none is picked yet); `steam` what
it changes in Steam, null when none of these: `compat_tool` (its
`steam.compat_tool`, the tool its forced apps and shortcuts run with, or
""), `forces` (the apps of `steam.force_compat_tool`) and `hooks` (the apps
of `steam.hooks`, each once) as `{"app","name"}`, and `shortcuts` (each
`steam.shortcuts` entry as `{"name"}`); an app's `name` is the one in its
`steamapps/appmanifest_<app>.acf` in Steam's own library
(`~vapor/.local/share/Steam`), else in the first library on an adopted game
drive (config.json `storage.libraries` whose `mountpoint` is
`/var/mnt/<name>`) that has one: the drive's top, its `SteamLibrary`, then
each library `steamapps/libraryfolders.vdf` lists on that drive (a path
vapor wrote only picks a directory below a drive's folder, never a place to
read from); read through gamerfs, again only once the file's mtime or size
changed, on one line, at most 128 characters; else ""; `wanted` whether
the user added it or it is core. The document's `skip_once` says whether the next
boot mounts no extension (`skip-once` exists). `state` is the first of these
that applies, with `reason` (at most two sentences: what happened, then what
to do) only for `needs-attention` and `not-in-this-version`:
1. `installing` while its image downloads or seals (`progress`: its bytes so
   far), or while its helper's `Install` runs, waits for its turn or, after
   a try that failed, comes again by itself (this boot mounted it, it is
   wanted or core, without `settings/<id>.installed` and with tries left;
   `progress` null);
2. `needs-attention` when it is wanted or core (one removed since the last
   reconcile goes on to 3 or 6) and its image cannot be had
   (the source failed: "VaporOS couldn't download it. Check the internet
   connection, then select Try again."; the source served other bytes: "Its
   download didn't match what this version of VaporOS expects, so VaporOS
   didn't use it. Try again later."; no space; a disk that cannot seal;
   damaged; the error itself only goes to the journal), the
   desired set it is in failed its trial (its fingerprint is in `failed`;
   "Try again"), or its trial or this boot could not start it (a skip
   reason); when its helper's `Install` did not finish after its last try
   this boot, or its `Remove` did not finish, while it is wanted, core or
   mounted ("Setting up <name> didn't finish. Try again, or remove it."
   without "or remove it" for core, or "Removing <name> didn't finish. Try
   removing it again."; or, when the error is the helper's refusal with a
   code its helper words (`extensions.Refuse`, `MessageWords`), that
   sentence; the error goes to the journal); when a `required`
   disk setting has no drive ("Pick a game drive for <name>, then select
   Try again.");
   while it runs and is wanted or core, when one of its helper's status
   lines has tone `error` (a Steam shortcut the user deleted, say); and when
   it is wanted or core and not running and what it waits for will not come
   by itself: a requirement whose image cannot be had, or a boot with
   `vos.ext=0` or `skip-once`, or with reason `tries-write` or `no-report`
   (after those a restart is not needed, see Reconcile);
3. `restart-needed` when a restart changes it: the pending set adds it (it
   is wanted or core), it is mounted and no longer wanted, or the module
   options its settings render differ from those this boot started it with;
4. `installed` when this boot mounted it;
5. `not-in-this-version` when it is wanted and the booted catalog lacks it;
6. `not-installed` when it is neither wanted, core nor mounted (also one
   removed before the restart that would have added it).

A wanted or core extension of the booted catalog that none of these fit is
`installing` too (`progress` null): its image is still to come, or the
reconcile that proposes it still to run. One that cannot get there by itself
needs attention (2), so a card never stays `installing`, and a core
extension is never `not-installed`. `restart.needed` is whether a restart
would try `pending` (see Reconcile), which the `restart-needed` cards wait
for; it is `/status`'s restart kind `extensions` except while `skip-once`
exists. Then the next start mounts no extension, so `/status` has no such
kind and `restart.auto` is false, while the cards stay `restart-needed`
and `restart.needed` true: the change applies at the restart after that.
`restart.reason` says what a restart finishes, by name ("Restart to finish
adding CoolerControl.", with `skip-once` "The next start is without
extensions. Restart again after it to finish adding CoolerControl."), ""
while none is needed; `restart.auto` whether VaporOS may still restart by
itself for it (below). One change to `wanted`
or the settings runs at a time; each answers the document and asks for a
reconcile. Add, remove and settings fail closed: when a shipped descriptor
they check (of the extension, of what an add brings with it, or of a wanted
or core extension an add is checked against) cannot be read, they change
nothing (409).
- **Add** (POST `/extensions/{id}`) refuses an id the booted catalog lacks
  (404, or 409 when it is wanted: not in this version), a core one (409),
  `options` that are not values of its settings (400), adding an extension
  (with what it requires) that names a wanted or core extension, or a
  capability one provides, in `conflicts`, is named so by one, or provides a
  capability one of them provides (409), an extension it adds with a
  `required` disk setting and no drive for it, in `options` for the
  extension itself, else in its `settings/<id>.json` (400: "<name> needs a
  game drive. Pick one to add it.", or for a requirement "<name> needs
  <requirement>, which needs a game drive. Add <requirement> first."),
  images that do not fit with 2 GiB to
  spare or a disk that cannot seal (409), and, when it adds an extension that
  runs as root or sets module options, or an option feeds module options,
  a missing or wrong admin password (403; checked under the sign-in limit as
  POST `/auth/password`: 429, 503). Then, under ext.lock, it and what it
  requires (less core) join `wanted`, and each of them that has settings but
  no `settings/<id>.json` gets one (the `options`, for it, and the defaults).
  One still mounted, removed before the restart, gets back, once its helper
  lock is free (a removal under way holds it) and if it is still wanted
  then, its `system` and `home` data areas (a purge deleted them) and the
  units its removal stopped (`systemctl start`, or `systemctl --user -M
  vapor@ start`, template instances by name), and its helper's `Install`
  runs again.
- **Remove** (DELETE `/extensions/{id}`, `purge` `0` or `1`, else 400)
  refuses core and an extension a wanted or core one requires (409). It
  leaves `wanted` (under ext.lock); then it takes the extension's helper
  lock, stopping (cancelling) its helper's `Install` under way and waiting
  for it, and, unless it was added back meanwhile: when this boot mounted
  it, its `services` stop now (`systemctl stop`, or `systemctl --user -M
  vapor@ stop`; every instance of a template), noting first which of them
  run (`systemctl list-units --state=active,activating,reloading`, for user
  units without a session, see Units; when that fails, its units that are
  not templates); its helper's `Remove` runs (with `purge`, unless it was
  added back by then) only when this boot mounted it
  or `settings/<id>.installed` exists; `settings/<id>.installed` goes; and,
  with `purge`, whether or not the helper ran, its data goes (library areas
  are its helper's to delete), unless it was added back by then. Under the
  lock of the changes to `wanted` and the settings it is only moved aside,
  each area renamed to `.trash-<id>-<unix nanoseconds>` beside it (the
  system area by root; the home area through gamerfs, which never follows
  a link in vapor's tree), and `settings/<id>.json` deleted; after that
  lock, in the background and counting as busy `adding an extension`, the
  system trash is deleted as root and the home trash as vapor (`rm -rf`),
  within 30 minutes. So a change through the API never waits for a large
  deletion, and adding the extension again meanwhile gets new, empty
  areas. vosd deletes the trash left in `data/` and in
  `~vapor/.local/share/vaporos/ext/` at its start (listed under that lock,
  so a purge after it moves aside names it did not list). When its helper's
  `Remove` failed, the system data area and `settings/<id>.json` stay: they
  record where what is left is (Star Citizen's drive), so removing it again
  once that is fixed still finds it; the home area goes all the same. When
  it was added back while all this ran, the removal ends by making its
  `system` and `home` data areas and starting the units it stopped (what it
  stops after that the add starts); the next reconcile has its helper's
  `Install` run again. Its files stay mounted until the restart. A helper
  that fails becomes the card's `reason` (not when it was added back); the
  removal stands.
- **Settings** (PUT `/extensions/{id}/settings`): every key one of its
  settings and every value one it takes (`bool` true or false, `choice` one of
  `choices`, `disk` `/var` for the system drive, `/var/mnt/<name>` for a
  game drive's folder, `<name>` of 1 to 255 `[A-Za-z0-9._-]` and not `.` or
  `..`, or "" for none, which a `required` one does not take), else 400; changing a
  setting a `module_options` entry names takes the admin password (403, 429,
  503). They are saved under ext.lock. The module options of a set are what
  its extensions' helpers render from their settings, less any line for a
  `module param` its descriptor does not list, so changing one is a new
  `pending` set, which the next restart tries.
- **Actions** (POST `/extensions/{id}/actions/{name}`, `args` an object of
  at most 64 KiB, or absent, else 400) run one of its descriptor's actions
  (else 404) through its helper, only while this boot mounted it (409),
  under its helper lock, within 10 minutes (the wait for the lock included)
  and even when the page goes away: one with `run_as` `root` in vosd, every
  other as `vapor` through `vos ext action <id> <name> [--args <json>]`
  (exit 3 is 404). A failure is 500 "<label> didn't finish. Try again.", or
  "<label> didn't finish in time. Try again." when the 10 minutes ran out
  (the action's `label`); why (that command's last line) and the `args` go
  to the journal only. After one that worked, `steam.json` is written again
  (a helper's Steam parts may follow it).
- **Try again** (POST `/extensions/{id}/retry`) removes the desired set's
  fingerprint from `failed` and lets its helper's `Install` run again.
- **Start without extensions** (POST `/extensions/skip-once`) writes
  `skip-once`; DELETE `/extensions/skip-once` removes it.

After each reconcile vosd has the helper's `Install` run (as root, within 10
minutes) for every extension this boot mounted that is wanted or core and
has no `settings/<id>.installed`, which it writes after; on an extension
trial, only once `vos health` passed it. These run one at a time, beside the
reconciles (which go on fetching and proposing), and a reconcile that asks
while they run has them looked at again after. A failure is tried again
after 1 minute (2 after the second), the card `installing` meanwhile, at
most 3 times a boot; after the third it is the card's `reason`, and only
"Try again" tries more. Each extension's helper calls (`Install`,
`Remove`, actions, `PasswordChanged`) take its helper lock, held across
the call, so they run one at a time, and count as busy `adding an
extension`. An `Install` checks under the lock that the extension is still
wanted and not set up, then that each `required` disk setting has a drive:
without one it does not run, the card's `reason` is "Pick a game drive for
<name>, then select Try again." and nothing tries again by itself; else
vosd makes its `system` and `home` data areas first. One that ends with the
extension no longer wanted writes no marker, and its helper's `Remove`
undoes it unless a removal waits to.

When the admin password changes (POST `/auth/password`, or POST
`/auth/setup` on an installed system), vosd calls, beside the request, the
optional `PasswordChanged` of the helper of each extension this boot
mounted that is still wanted (CoolerControl's sign-in keeps a copy), as
root, under its helper lock and within 10 minutes; a failure goes to the
journal.
`extensions.state` carries the document whenever it changes (vosd also
builds it every 5 s, for its helpers' status lines), at most every 250 ms
and never the same one twice in a row.

**Auto-restart:** while a restart would try `pending`, `restart.auto` holds
and `skip-once` does not exist, vosd restarts the PC at the end of a pass of
the idle-shutdown policy that saw the PC idle (every busy reason checked in
that pass) for 2 minutes, when `vos-health.service` is active (it passed
this boot; asked within 5 s) or the boot is older than 5 minutes, with no
idle shutdown on its way or due within 5 minutes (the wake boot tries the
set anyway). Under the update lock and then ext.lock (each waited for at
most 5 s, the second from when the first was had), it checks again that a
restart would try `pending` and `skip-once` does not exist, records the
restart in `autorestart.json` and reboots through the guard of POST
`/system/reboot` (after what *Going back* in Steam does first, asked for
within 30 s; nothing while a restart or power off is on its way, and the
record is then dropped). It first publishes the
`system.message` the welcome screen shows: "Restarting to finish adding
<name>" (or removing, or changing extension settings), or, when the restart
starts another VaporOS first (GET `/update` `next_boot`), "Restarting to
install VaporOS <v>; <name> is added after the next restart" for a newer
one and "Restarting to go back to VaporOS <v>; <name> is added after the
next restart" for any other (as `/status` tells `update` from `rollback`).
Like idle shutdown and wake, it thus also boots a staged update or rollback.
`restart.auto`, the circuit breaker: none yet for the pending set's
fingerprint, or one from another VaporOS version (an OS trial does not try
`pending`), and fewer than 3 in the last 24 hours (one timed in the future
counts); it is false while `skip-once` exists. After that only a restart
from the control center applies it.

**CoolerControl** (`extensions/coolercontrol/`, helper
`internal/extensions/coolercontrol`; a system extension that runs as root).
Packages `cachyos-extra-v3/coolercontrold` and `extra/liquidctl`, less liquidctl's
`usr/lib/udev/rules.d/71-liquidctl.rules` (a `uaccess` rule, with no seat to
act on); provides `fan-control.hwmon` and `fan-control.amdgpu`; permissions
`service` (`coolercontrold.service`, system) and `modules`
(`modules-load.d/vos-coolercontrol.conf`: `drivetemp`). Its web UI is port
11987, proxied to `127.0.0.1:11985` (HTTP API, Extension web UIs). Its
system data area holds `config/` (`CC_CONFIG_DIR`: `config.toml`,
`.passwd`), `data/` (`CC_DATA_DIR`), `vaporos.json`
(`{"passwd_sha256","daemon"}`, `prepare`'s record) and `vaporos.lock`, an
flock that `prepare` and `PasswordChanged` each hold while they read and
write `.passwd` and `vaporos.json` (waiting for it until their time runs
out), never during the backup.
- The drop-in `coolercontrold.service.d/vos.conf` sets `CC_CONFIG_DIR`,
  `CC_DATA_DIR`, `CC_PLUGINS_DIR=/usr/lib/vos/ext/coolercontrol/plugins`
  (empty and in the image: no plugin runs), `CC_HOST_IP4=127.0.0.1`,
  `CC_HOST_IP6=::1`, `CC_PORT=11985`, `CC_TLS=OFF` (`false` would turn TLS
  on) and `CC_SERVICE_MANAGER=OFF`. Since coolercontrold 5.1 its
  gRPC service is on `CC_PORT` itself, behind the same sign-in and the
  firewall's upstream rule; 5.0 served it without a sign-in on `CC_PORT`+1
  (11986), which is why `CC_PORT` is never 11986 (gRPC then took vosd's
  11987). Then
  `StateDirectory=vos/ext/data/coolercontrol`,
  `RuntimeDirectory=coolercontrold`, `ProtectSystem=strict`,
  `ProtectHome=yes`, `PrivateTmp=yes`, `ReadWritePaths=` the data area,
  `NoExecPaths=/var /run /tmp`, `ExecPaths=/usr`,
  `CapabilityBoundingSet=CAP_SYS_MODULE CAP_SYS_RAWIO CAP_DAC_OVERRIDE
  CAP_DAC_READ_SEARCH CAP_FOWNER CAP_CHOWN CAP_SYS_NICE` (no
  `CAP_SYS_ADMIN`; no `ProtectKernel*` or `PrivateDevices`: it writes
  `/sys`, reads `/dev/port` and hidraw, loads drivers) and
  `TimeoutStartSec=300s`; then `ExecStartPre=` `/usr/bin/vos ext
  coolercontrol prepare`, `-/usr/bin/coolercontrold detect --load` (`-`:
  a board with no driver to load still starts the daemon) and
  `+/usr/bin/vos ext coolercontrol fans snapshot`, in that order, and
  `ExecStopPost=+/usr/bin/vos ext coolercontrol fans restore`, which runs
  after any stop (`+`: outside the sandbox, for `/run/vos`). Its `[Unit]`
  has `StartLimitIntervalSec=30min` and `StartLimitBurst=5`: upstream's
  `Restart=always` stops after five starts in 30 minutes (which holds five
  that each run out `TimeoutStartSec`), and the daemon stays down, its fans
  put back, until the next restart.
- `prepare` (in the sandbox, `CC_CONFIG_DIR` and `CC_DATA_DIR` from the
  environment when absolute) makes `config/` and `data/` (0700), then:
  1. copies auth.json's argon2id PHC string, as it is (no newline;
     coolercontrold verifies it with the parameters in it), to `.passwd`
     (0600) when that file is missing or still holds the bytes it wrote last
     (their sha256 is `passwd_sha256`); one changed in CoolerControl stays.
     Without auth.json, or with a hash that is not argon2id, it fails, so
     the daemon never starts with its default password. A new VaporOS
     password reaches CoolerControl at once through its helper's
     `PasswordChanged` (below), else at the daemon's next start;
  2. when `usr/lib/vos/ext/coolercontrol/packages.txt` names a
     `coolercontrold` version other than `daemon`, runs `coolercontrold
     backup` (in the data area, at most 2 minutes) if `config.toml` exists,
     and records the version (in `vaporos.json` as it is then, so a
     password `PasswordChanged` copied during the backup stays recorded); a
     failed backup is logged and tried again at the next start, and without
     `config.toml` the version is only recorded;
  3. writes `config.toml` (the file made when missing, everything else in
     it kept): an empty `[devices]`, `[legacy690]` and `[device-settings]`
     table where the file lacks one (coolercontrold stops on a file without
     them), and in `[settings]` `ipv4_address = "127.0.0.1"`,
     `ipv6_address = "::1"`, `port = 11985` and `tls_enabled = false` at
     every start (an older `port = 11986` too); `poll_rate = 1.0` and
     `drivetemp_suspend = true` only where the table lacks them, so a
     choice made in CoolerControl stays. A
     `config.toml` it cannot change (settings as dotted keys or an inline
     table, a table or key twice, a value never closed) fails the start.
- `fans snapshot` records, in `/run/vos/coolercontrol-fans.json`
  (`{"fans":{"<key>":"<mode>"},"duty":{"<key>":"<duty>"},"curves":{"<path>":"<sha256>"}}`,
  0600, atomically): the value of every
  `/sys/class/hwmon/hwmon*/pwm<N>_enable` under the key `<device>/pwm<N>_enable`
  (`<device>`: the realpath of `hwmon*/device`, else of `hwmon*` itself);
  for one that is 0 (full speed) or 1 (manual), `pwm<N>`'s duty (0-255)
  under `<device>/pwm<N>`; and the sha256 of every amdgpu OverDrive fan
  curve, `<realpath of hwmon*/device>/gpu_od/fan_ctrl/fan_curve`, under its
  path. It never replaces a key it has: a restart of the daemon, or a chip
  whose driver loads later, keeps what the firmware set. `fans restore`
  first writes `r` (reset), then `c` (commit), to every recorded fan curve
  whose sha256 differs now, which gives the fan back to the card's
  firmware; then, wherever the chip is numbered now, it writes back every
  recorded mode (1 to 3 digits) that differs, and a recorded duty that
  differs only while the fan is in manual mode, the one mode every driver
  takes a duty in: after the mode when that is 1, before it when it is 0
  and the fan is in 1. USB devices (liquidctl's) are not put back: they
  keep their last setting until the PC turns off, as the card says.
- Its helper's status: nothing while it is not mounted or no longer
  wanted; "CoolerControl is starting." (no tone) while the unit activates;
  nothing while the unit is active and `GET
  http://<proxied upstream>/handshake` answers 200; otherwise
  "CoolerControl isn't running. Restart VaporOS, or remove it."
  (`warning`). It looks at most every 5 s. Its module options: setting
  `gpu_fan_curves` gives `options amdgpu ppfeaturemask=0x<hex>`, the running
  `/sys/module/amdgpu/parameters/ppfeaturemask` (hex or decimal) with
  `0x4000` (OverDrive) added, so this boot's own option renders the same
  line again. Before amdgpu has loaded (that file missing) it is the value
  of the first such line of `/run/modprobe.d/vos-ext.conf`, else of the
  booted set's `modprobe.conf`, with `0x4000` added; without one, the
  kernel's default `0xfff7bfff` with `0x4000` added when a PCI device under
  `/sys/bus/pci/devices` has `vendor` `0x1002` and a `class` of
  `0x03xxxx` (an AMD display controller), and nothing without; never a
  line when the mask would be `0xffffffff`. So the set's options, and with
  them its fingerprint, do not change with when the driver loads.
  `it87_conflicts` gives `options it87 ignore_resource_conflict=1`. Its
  `Remove` stops `coolercontrold.service` while it is mounted (whose
  `ExecStopPost` puts the fans back), runs `fans restore` itself in case
  that could not, and with `purge` deletes the data area. Its optional
  `PasswordChanged`, when the VaporOS password changes, copies the new
  hash to `.passwd` on `prepare`'s terms (only while it is still the copy
  `passwd_sha256` names, updating that; one changed in CoolerControl
  stays), under `vaporos.lock`, and does nothing while there is no data
  area or no `.passwd` (the next start writes it); coolercontrold reads
  `.passwd` again when its mtime changes.

**TruckersMP** (`extensions/truckersmp`, `internal/extensions/truckersmp`;
requires `proton`). Its image holds the injector alone,
`usr/lib/vos/ext/truckersmp/truckersmp-cli.exe` (truckersmp-cli 0.11.0, MIT,
pinned by its release tarball's sha256). In Steam it forces
`proton-cachyos-slr` on ETS2 (227300) and ATS (270880) and hooks both, so
single-player and multiplayer share each game's own prefix
(`<library>/steamapps/compatdata/<app>`); its shortcuts `ets2` "TruckersMP
(ETS2)" and `ats` "TruckersMP (ATS)" run vos, without a compatibility tool
(`exe` `/usr/bin/vos`, `start_dir` its home data area, `args` `ext
truckersmp mp <key>`). Sunshine lists `/usr/bin/vos ext truckersmp mp
ets2|ats` under the shortcuts' names, standing for them. Both shortcuts and
entries stay whether or not their game is installed (Steam keeps a
shortcut's id and art only while it stays listed); `mp` says when a game is
missing. Its descriptor's `downloads` name the mod (about 640 MiB, at
install, and each new version) from `download.ets2mp.com`, the file list
from `update.ets2mp.com` (at install, and at each sync: at least once a
day) and the version API from `api.truckersmp.com` (at install, and every
hour), each as an `install` and an `update` entry, the update entries
saying how often in their `what`.
- *Files* (the home data area, `vapor`'s): `bin/truckersmp-cli.exe` (a copy
  of the image's, which Proton's container cannot see; `setup` and the
  launch hook make it equal), `files/` (MODDIR, laid out as files.json
  says), `manifest.json`
  (`{"version","checked","games","files":[{"path","type","md5","size","mtime"}]}`,
  `mtime` in unix nanoseconds: written by a sync that finished, and deleted
  by one that changes files just before it moves its checked downloads into
  `files/`, so it always describes whole files),
  `partial/<md5>.part` (downloads, kept to resume) and `.sync.lock` (flock).
- *Sync* (`vos ext truckersmp sync`, as `vapor`, one at a time): it asks
  `https://api.truckersmp.com/v2/version` and
  `https://update.ets2mp.com/files.json` (`{"Files":[{"Md5","Type","FilePath"}]}`),
  takes the `system` files and those of each game a library has
  (`appmanifest_<app>.acf`) or the manifest holds, and refuses a list with a
  path that leaves `files/`. For each of those games the API must give the
  MD5 of `core_ets2mp.dll` (`core_atsmp.dll`) as `ets2mp_checksum.dll`
  (`atsmp_checksum.dll`), and files.json the same one; otherwise the sync
  downloads nothing and exits 4 (it tries again later). A file
  the manifest recorded with that MD5, size and mtime, or whose MD5 matches,
  stays; the others come from `https://download.ets2mp.com/files<FilePath>`,
  once per MD5 (HEAD for the size; where HEAD gives none, the GET's
  `Content-Length`, or its `Content-Range` total when resumed; then GET into
  `partial/<md5>.part`, resumed with `Range` where a part exists, a file of
  no bytes included: a 416 whose `Content-Range` is `bytes */N`, N the
  part's size, takes the part as whole when HEAD gave no size, and any
  other answer but the bytes after the part starts the file over; at most
  2 GiB a file and 8 GiB in all, the bytes downloaded counted against it
  as they come; given up after 60 s without data) and MD5-checked. Before
  downloading, the home data area's filesystem must have the bytes still to
  come (the sizes known, less what `partial/` holds, and the copies below
  of each file HEAD sized) plus 2 GiB free, checked again for each size
  only the GET gives and, once all are downloaded, for the copies of the
  files only the GET sized; otherwise the sync prints `{"short":N}` (the
  bytes missing) and exits 5. Every
  refusal and failure so far leaves `files/` and the manifest as they were,
  so multiplayer keeps working with the files it has. Only once every
  download is checked does the sync delete the manifest and move the
  downloads into place (renamed; the other files of an MD5 get a copy).
  Files of the old manifest no longer listed go. Its progress lines'
  `total` is the sum of HEAD's sizes, known before the first byte, or 0
  (not known) until every download is done when HEAD gives a size for not
  every file.
- *vosd* runs the sync as `vapor` (runuser; its progress lines read as they
  come; within 4 hours; exit 3 counts as done, exits 4 and 5 the card words
  itself) from `Install` (after `setup`; a `setup` that fails fails
  `Install` with `setup-failed`, "Setting up TruckersMP didn't finish
  because VaporOS couldn't copy its launcher. Try again, or remove it."),
  and, while this boot
  mounted the extension and `settings/truckersmp.installed` exists, when it
  builds the card and a sync is due: no manifest, the API's `name` (asked at
  most hourly, every 10 minutes while unanswered; 15 s, 64 KiB) other than
  the manifest's `version`, a manifest a day old, or a game installed that
  it lacks; never two at once, nor two it starts by itself within an hour,
  unless a game it lacks was installed since the last one started (vosd
  remembers the games it saw installed then): that sync could not have
  fetched its files, and `mp` refuses (`no-files-<key>`) until it has.
  A running sync is busy `updating TruckersMP` until no bytes came for 2
  minutes. `Remove` stops it.
- *Multiplayer:* `vos ext truckersmp mp ets2|ats` (as `vapor`: from the
  shortcut, through `vos ext launch --shortcut`, or from Sunshine) refuses,
  with a message (see Dispatcher messages: codes `needs-update-<key>`,
  `steam-pending`, `launch-options-<key>`, `running-<key>`, `starting`, `not-installed-<key>`,
  `no-files-<key>`, `updating`, `handoff-failed` and, from `handoff`,
  `steam-silent`, each with its sentence in the helper; the launch hook's refusals add
  `linux-<key>` and `launcher-failed`, and `Install`'s `setup-failed`, all
  returned as `extensions.Refuse` with their code), while
  `/var/lib/vos/ext/steam.json` cannot be read or has `dispatcher` false
  (`needs-update-`, "TruckersMP didn't start because it needs the next
  VaporOS update. Until then, ETS2 starts from Steam in single-player.",
  ATS for `ats`: the game's launch options lack the dispatcher, so the
  hook would never take the flag and the game would start in
  single-player); then, as `dispatcher` true reaches the launch options
  only at the next prepare (as Steam starts or stops; the Steam restart
  vosd asks for waits for a quiet moment), while prepare's record does
  not show `/usr/bin/vos ext launch --app <227300|270880> %command%` in the
  game's `launch.<accountid>.wrote` for the account Steam signs in
  (loginusers.vdf's `MostRecent`; every account it lists, as prepare
  counts them, when none is marked; none at all counts as not shown), or
  either file cannot be read (`steam-pending`, "TruckersMP didn't start
  because Steam hasn't picked up its settings yet. Restart VaporOS, then
  try again."); while that account's options are recorded as `conflict`
  (several `%command%`, which prepare never wraps and no restart changes:
  `launch-options-<key>`, "TruckersMP didn't start because ETS2's launch
  options in Steam have %command% more than once. Keep one, then restart
  VaporOS.", ATS for `ats`); while a reaper of 227300
  or 270880 runs (`running-`),
  while `vos-ext-handoff.service` is loaded (`starting`),
  when no library has the game (`not-installed-`), or when the game's
  files fail the quick check: `no-files-` when the manifest lacks the
  game, or without a manifest `files/` lacks its core library, else
  `updating`. Otherwise it writes the flag
  `$XDG_RUNTIME_DIR/vos/truckersmp-mp.json` (`{"game","created","nonce"}`,
  0600; valid for 15 minutes, and up to 1 minute in the future) and runs
  `systemd-run --user --collect --quiet --unit=vos-ext-handoff -- /usr/bin/vos
  ext truckersmp handoff <game> <id> <nonce>` without `LD_PRELOAD`,
  `LD_LIBRARY_PATH`, `STEAM_RUNTIME*` and `PRESSURE_VESSEL*` (Steam's
  overlay and runtime, as for a hook's programs), `<id>`
  the AppId of the nearest reaper above it (0 when none is); when that fails
  the flag goes. `handoff` waits until no reaper with that AppId (as app id
  or game id) is left, at most 30 s, then 2 s more (with 0, not at all), and hands
  `steam://rungameid/<227300|270880>` to Steam as `vos session launch` does;
  when Steam never takes it, the flag goes and a message says so.
- *Launch hook* (as `vapor`, in `vos ext launch` for 227300 and 270880):
  only when the command holds an absolute `.../bin/win_x64/eurotrucks2.exe`
  (`amtrucks.exe`; any case) and a valid flag for that game exists does it
  take the flag (renamed away first: once), deleting one that is not valid
  and leaving one for the other game. Then the quick check (each `system`
  and game file has the manifest's size and mtime, the core library its
  MD5): stale files refuse the start with `mp`'s code for them (`updating`
  or `no-files-<key>`), never turning it into single-player. Otherwise the
  executable becomes `<home data area>/bin/truckersmp-cli.exe GAMEDIR
  MODDIR` (GAMEDIR two levels above the executable's folder), followed by
  Steam's arguments for the game or, without any, `-rdevice gl -nointro
  -64bit`; when the injector cannot be copied there, it refuses with
  `launcher-failed` ("TruckersMP didn't start because VaporOS couldn't set
  up its launcher. Restart VaporOS and try again."). A command that holds
  the Linux build instead (`.../bin/linux_x64/eurotrucks2`, `amtrucks`)
  while a valid flag for that game exists takes the flag and refuses the
  start with `linux-<key>` ("TruckersMP didn't start because ETS2 isn't set
  to run with Proton. Restart VaporOS and try again."). The dispatcher
  records each with its code, so vosd shows its sentence. Every other start
  passes untouched. For its shortcuts it adds
  `ext truckersmp mp <key>` when the command ends in `/usr/bin/vos` (a
  prepare that wrote no `args`).
- *Card* (no lines of its helper while it is not mounted and set up, but
  for a sync that runs; vosd's own line while `dispatcher` is false comes
  first, see Control center): the game versions the API supports, each
  installed game's version (the last `init ver.` in `game.log.txt` of its prefix's
  `Documents/<game>`, else of `~/.local/share/<game>`, read through
  gamerfs) against them or the branch it is held on (and, once the API
  supports a newer version than that, whether that one is the game's
  latest). Of a held game whose logged version is another than its
  `branch`'s it promises the switch at Steam's restart only while prepare's
  record (`~/.local/state/vaporos/steam.json`, the app's `beta.request`,
  read through gamerfs) lacks the entry's `request`; once prepare applied
  it, the game's appmanifest (`UserConfig` `BetaKey`, read through gamerfs)
  tells whether Steam still has it on that branch (it runs that version,
  or for `""` its latest, from its next start) or it was moved off in
  Steam (its version against the supported one or, logged on the held
  version, that it was moved off; either with "Switch to the supported
  version."). Then the files (downloading n %, or the bytes so far while
  the sync's total is 0; ready, out of date, or, while they are behind, a
  sync that failed: for want of free space, with how much to free; for
  want of the API's checksum; or otherwise).
- *Actions:* `copy-profiles` (as `vapor`, through `vos ext action`) copies each folder of
  `~/.local/share/<game>/profiles` that the prefix's
  `Documents/<game>/profiles` lacks (through a hidden folder renamed whole;
  no symbolic links), for each game whose prefix exists; a copy that fails
  says "Couldn't copy the <game> profiles. Try again." and logs why.
  `switch-branch` (as `root`) writes `branch.json` in its system data area
  (`{"apps":{"<app>":{"branch","request","latest"}}}`): an installed game
  whose logged version is newer than the API supports gets
  `temporary_<major>_<minor>` of the supported version, with `latest` that
  logged version; a game held on another branch than the supported one
  gets the supported one's, or `""` (its latest version again) once the
  API supports `latest` or newer (the newer of `latest` and its logged
  version); a game held on the supported one's whose logged version is
  another, or whose appmanifest asks for another branch since prepare
  applied its request (as the card reads them), gets that branch again
  (`latest` the newer of `latest` and its logged version). Each game it
  changes gets a new `request` id (the switch's UTC
  time, `YYYYMMDDTHHMMSS.nnnnnnnnn`); every other entry stays as it was, id
  included. The helper's `SteamParts.Beta` passes each entry to prepare as
  `{"branch","request"}`, so prepare applies each switch once and a branch
  picked in Steam afterwards stays. `latest-branch` (as `root`) deletes
  the file, so prepare puts back the branch from before.
- *Removal* stops a sync and deletes `branch.json`; steam.json then
  releases 227300 and 270880 (they stay on Proton, the user's from now on)
  and prepare resets the branch VaporOS set. Purging deletes the home data
  area as `vapor`.

**Star Citizen** (`extensions/star-citizen`, helper `internal/extensions/starcitizen`;
requires `proton`, no packages). A Steam shortcut "Star Citizen" (`launcher`,
run with `proton-cachyos-slr`) whose target is the RSI Launcher's installer
in a Proton prefix on the drive the person picks; the launch hook turns it
into the launcher's start. The image ships one udev rule,
`usr/lib/udev/rules.d/70-vos-star-citizen-hotas.rules` (`udev` permission):
`SUBSYSTEM=="hidraw", ATTRS{idVendor}=="231d|3344|044f", GROUP="input", MODE="0660"`,
so vapor (group `input`) opens the hidraw nodes of VKB, Virpil and
Thrustmaster sticks on USB. No sysctl: the base's `vm.max_map_count` is
already 1048576.
- *Drive.* The setting `disk` ("Game drive", `"required": true`: the
  install dialog asks for it, and vosd refuses an install without one) is
  the drive's folder: `""` is no drive picked yet; `/var` is the system
  drive (a stored `/state`, which earlier control centers offered, is
  accepted and read as `/var`), and the prefix is its home data area,
  `/var/home/vapor/.local/share/vaporos/ext/star-citizen`;
  `/var/mnt/<name>` (`/mnt/<name>` reads the same) is a game drive, and the
  prefix is `/var/mnt/<name>/VaporOS/star-citizen` (its `library` data
  area). Any other value is refused (`unknown-drive`, below). The prefix
  is fixed at install: a drive picked later applies only after removing
  Star Citizen and adding it again (its card says so). `state.json`'s
  `prefix` names the place; its `disk` is the setting the install used,
  normalized (`/var` for the system drive); its `uuid` the filesystem the
  prefix is on (a state without a valid one is no state); `removed`, only
  ever `true` and absent from a setup's record (an older file without it
  is a setup), is Remove's mark (below): that setup is over, and the record
  stays only so a later purge finds what is left of it. One function
  (`setUp`) decides whether Star Citizen is set up: a record that is not
  marked removed. The card's status, Steam, the launch hook and
  fetch-installer read a removed record exactly as no record; only Install
  and Remove read the record itself.
- *Messages.* The helper refuses with codes it words (`MessageWords`,
  through `extensions.Refuse`), so the person reads one sentence per
  situation wherever it comes from: as Install's or Remove's reason on the
  card, as a status line, and from the dispatcher's record of a refused
  launch. The sentences name no drive; the card's status does. Any other
  error of the helper is the card's generic reason; every error's detail
  goes to the journal only.

  | Code | Sentence |
  | --- | --- |
  | `drive-not-connected` | "Star Citizen's drive isn't connected. Connect it, then try again." |
  | `files-missing` | "Star Citizen's files are missing from its drive. Remove Star Citizen and add it again." |
  | `files-elsewhere` | "Star Citizen's files aren't where VaporOS put them. Remove Star Citizen and add it again." |
  | `setting-up` | "Star Citizen is still being set up. Start it again once its card says it's installed." |
  | `installer-missing` | "Star Citizen's installer is missing. Remove Star Citizen and add it again." |
  | `no-drive` | "Pick a game drive for Star Citizen on its card, then select Try again." |
  | `unknown-drive` | "VaporOS doesn't know the drive picked for Star Citizen. Pick another one on its card, then select Try again." |
  | `wrong-filesystem` | "Star Citizen can't run from the drive picked for it because of how that drive is formatted. Pick a drive formatted as ext4, btrfs, xfs or f2fs, then select Try again." |
  | `no-space` | "The drive picked for Star Citizen doesn't have enough free space. Free up space or pick another drive, then select Try again." |
  | `cant-write` | "VaporOS couldn't write to Star Citizen's drive. Check that it has space, then try again." |
  | `feed-unreachable` | "The RSI Launcher's download page didn't answer. Check the internet connection, then try again." |
  | `download-failed` | "The RSI Launcher's installer didn't download. Check the internet connection, then try again." |
  | `installer-mismatch` | "The RSI Launcher's installer didn't match the fingerprint its publisher lists, so VaporOS deleted it. Try again later." |
  | `files-stay` | "Star Citizen's drive isn't connected, so its files stay on it." |
  | `cant-delete` | "VaporOS couldn't delete Star Citizen's files from its drive, so they stay on it." |
- *Out of reach.* One judgement (`locate`) for the card's status, Install,
  fetch-installer and the launch hook, from the place and the filesystem
  Install recorded (`state.json`'s `uuid`): a game drive that is not
  mounted exactly at its folder, with nothing mounted between it and the
  prefix (`/proc/self/mountinfo`; an empty mount point lies on the system
  drive, where 100+ GB must never land by accident), or that holds another
  filesystem than the recorded one, is `drive-not-connected`, so another
  drive with the same name is not connected whether or not it holds a
  prefix; on the drive that is there, a marker `<prefix>/.vaporos-drive`
  that is missing, not a regular file reached without a symlink (read
  through gamerfs, by root and by vapor alike) or that holds another UUID
  is `files-missing`; on the system drive, anything wrong is
  `files-missing`. Install, which writes the marker, looks at nothing in
  the prefix: for a prefix no setup records (`state.json` names another
  one, none, or is marked `removed`) it takes whatever is mounted at the
  drive's folder; for the one a setup records, that drive must hold the
  recorded filesystem (`drive-not-connected`; on the system drive
  `files-missing`), so a setup's own retries (Try again, vosd's retries
  after a failed download) never move Star Citizen to another drive with
  the same name. The pin holds that one setup, not the next: Remove marks
  the record whatever else it does (below), so adding Star Citizen again is
  a new setup, also on a new drive that took a dead one's name, where
  "Connect it, then try again" could never be done. vapor's checks (the
  launch hook, fetch-installer) read `state.json` (root's, 0644) and refuse
  (`files-elsewhere`) while it records no setup (no prefix, or a record
  marked `removed`), and a directory that is not one of the two places
  above; fetch-installer
  also refuses the other place, where the launch hook uses the recorded
  prefix (below).
- *Install* (the helper's `Install`, root, after the restart that mounts
  it). Before it touches any drive it refuses while none is picked
  (`no-drive`) and an unknown one (`unknown-drive`). Then it refuses, as the
  card's reason: a game drive out of reach (above), a filesystem not in the
  `games` area's `fs` (ext4, btrfs, xfs, f2fs; `wrong-filesystem`), a prefix
  path with anything but `[A-Za-z0-9/._-]` (the LUG: no special characters)
  or a filesystem without a UUID (the link in `/dev/disk/by-uuid` that
  resolves to the mount's source device; both `unknown-drive`), and, unless
  the launcher is already in the prefix, less than `min_free_gb` (150 GB,
  10^9 bytes) free (`statfs` of the mount point; `no-space`). Then it makes
  the prefix through gamerfs (vapor's, 0755, no symlink followed), writes
  the marker (the filesystem's UUID, one line; either failing is
  `cant-write`) and `/var/lib/vos/ext/data/star-citizen/state.json`
  (`{"disk","prefix","uuid","installer","version"}`, root's, 0644, atomic;
  vosd trusts only this file; without `removed`, so a removed record is a
  setup again; an earlier `installer` and `version` for the same prefix on
  the same filesystem are kept, from a removed record too when its own
  drive came back, never when another filesystem is there now), and runs
  `vos ext star-citizen fetch-installer --prefix <prefix>` as vapor (`sysd.AsGamer`). A failed fetch-installer is
  the code on its last line, `{"refused":"<code>"}`, when it is one
  fetch-installer prints (below), and the generic reason otherwise; none of
  its text reaches the card. On success `installer` and `version` are
  recorded; a failed download keeps the prefix recorded, so a removal finds
  it. When the launcher is already in the prefix and the recorded installer
  is in `installer/` (looked at through gamerfs), nothing is downloaded: the
  installer only runs on a first start.
- *Memory.* A PC with less than 16 GiB of memory, or less than 32 GiB of
  memory and swap together (`MemTotal` and `SwapTotal` in `/proc/meminfo`;
  swap counts zram, which CachyOS sizes as the memory), gets a warning
  line, never a refusal: "This PC has N GB of memory, and Star Citizen needs
  16 GB. It may not start, or it may close while you play." or "This PC has
  N GB of memory and swap together, and Star Citizen wants 32 GB. It may
  stutter or close in busy places." (N rounded to whole GiB). The limits
  allow 1 GiB and 2 GiB less: firmware and integrated graphics keep up to a
  GiB of a PC's memory, and zram sized as the memory counts that twice.
- *fetch-installer* (vapor) checks the prefix as the launch hook does,
  except that only the recorded prefix passes (above: `files-elsewhere`,
  `drive-not-connected`, `files-missing`), makes
  `installer/` (`cant-write`), reads `https://install.robertsspaceindustries.com/rel/2/latest.yml`
  (electron-builder's feed, at most 64 KiB, read line by line: top-level
  `version`, `path`, `sha512`, and the `files` list's `url`, `sha512`,
  `size`): the entry whose `url` is `path` (the first without one), its
  `sha512` (else the top-level one: base64 of 64 bytes) and `size` (1 byte
  to 4 GiB); `path` must match `RSI Launcher-Setup-[0-9A-Za-z._+-]{1,40}.exe`.
  It downloads `https://install.robertsspaceindustries.com/rel/2/<path,
  URL-escaped>` (https only, also through redirects) into
  `<prefix>/installer/<path>.part`, asking with `Range` for the bytes it
  lacks (a whole answer starts over), up to 3 times; checks size and
  SHA-512, deletes a file that does not match, renames it to `<path>`, and
  deletes the partial downloads (`RSI Launcher-Setup-*.exe.part`) there;
  other installers stay for the launch hook. A file already there with the
  right size and hash is kept, with its modification time set to now. A
  feed it cannot read is `feed-unreachable`, a download whose size or
  SHA-512 does not match `installer-mismatch`, any other failed download
  `download-failed`. When it refuses, it writes the detail to stderr and
  then `{"refused":"<code>"}` to stdout.
- *Steam.* Once a setup's `state.json` (not marked `removed`) names an
  installer, `SteamParts` gives the shortcut `exe`
  `<prefix>/installer/<installer>` and `start_dir` `<prefix>`. The file may be gone when Steam starts the shortcut: a newer
  download replaced it before Steam picked up the new target. The launch
  hook replaces that argument anyway, and a first start runs the newest
  installer there (below).
- *Launch hook* (vapor, `vos ext launch --shortcut star-citizen/launcher`).
  It acts on the last argument that is an absolute
  `<prefix>/installer/RSI Launcher-Setup-<v>.exe`; without one the command
  passes untouched. It refuses (exit 1), changing nothing, with a code the
  dispatcher records, so the person reads its sentence (Steam's log and the
  journal get the detail): `files-elsewhere` when `<prefix>` is not one of
  the two places above or `state.json` records no setup (none, or one
  marked `removed`), and an out-of-reach code (above) for the recorded prefix: a game drive must be mounted
  exactly at its folder and hold the recorded filesystem, and the prefix's
  marker must be reached without a symlink and hold its UUID. When
  `<prefix>` is the other place (Star Citizen was removed and added again
  on another drive, and Steam's shortcut names its old target until Steam
  picks up the new one), the hook goes on with the recorded prefix as
  `<prefix>` below, so nothing is written where Star Citizen was. Then it
  sets `STEAM_COMPAT_DATA_PATH=<prefix>` (Proton's prefix is `<prefix>/pfx`),
  `UMU_ID=umu-starcitizen` (protonfixes then add PowerShell and the Visual
  C++ runtime on the first start) and `GAMESCOPE_WSI_FORCE_BYPASS=1` in the
  game's environment, and replaces that argument. The last keeps gamescope's
  WSI layer from refusing the Vulkan renderer's swapchain when the game
  recreates it while its window is mid-resize (a change of resolution):
  without it the layer falls back to the Xwayland surface, which offers
  only B8G8R8A8 formats, and the game, which asks for R8G8B8A8_UNORM, stops
  with "Failed to create swapchain" (gamescope 3.16.31; Wine's offscreen
  windows are still never flipped):
  - when `<prefix>/pfx/drive_c/Program Files/Roberts Space Industries/RSI Launcher/RSI Launcher.exe`
    is a file, with that path and `--in-process-gpu --disable-gpu` (the
    launcher's Electron window can stay blank under gamescope otherwise; it
    draws in software). It also makes `.../Roberts Space Industries/StarCitizen/LIVE`
    and its `USER.cfg` (`pl_pit.forceSoftwareCursor = 1`, CRLF) when the
    folder has no `USER.cfg` in any case;
  - otherwise (the first start) with `C:\windows\system32\cmd.exe`, `/c`
    and `Z:<prefix, / as \>\installer\first-start.bat`, after writing
    `first-start.bat`, `vaporos.reg` and `USER.cfg` into `installer/`
    (CRLF; each replaced only when it differs; `cant-write` when it
    cannot). The batch file waits for each step (`start "" /wait`): the
    setup with `/S` (electron-builder's silent install, per machine into
    `C:\Program Files\Roberts Space Industries\RSI Launcher`), `reg
    import` of `vaporos.reg` (REGEDIT4:
    `HKCU\Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`
    `NoTrayItemsDisplay`=1, so closing the launcher quits it rather than
    hiding it in a tray gamescope does not show), `StarCitizen\LIVE` and
    its `USER.cfg` when missing, then the launcher with the flags above
    (exit 1 when the setup left no launcher). One Proton run does it all.
    electron-builder's own `--force-run` is not used: it starts the
    launcher through the Explorer shell as a non-elevated user and returns
    at once, which under Wine and gamescope may start nothing, and it
    leaves no step for the registry and USER.cfg.

  The first start's setup is the installer Steam's shortcut names
  (`state.json`'s `installer` when the shortcut names the other place) or,
  when that one is gone (a newer download replaced it before Steam picked
  up the new target), the newest `RSI Launcher-Setup-*.exe` in
  `installer/` (by modification time); with none there it refuses:
  `setting-up` while `state.json` names no installer yet (Install is still
  downloading it, or that failed and the card says why), `installer-missing`
  otherwise.
  Once the shortcut names the newest installer there, the hook deletes the
  others; until then they stay, as the shortcut may still name one.
  A start it does not refuse also makes `<prefix>/drive_c` a symlink to
  `pfx/drive_c` (relative; a link elsewhere is replaced through a temp link
  and a rename, anything else there is left and only logged, as is a
  failure): under Wine the RSI Launcher (2.17) starts the game from what
  `winepath -u` makes of its `C:` path with `/pfx/drive_` turned into
  `/drive_`, which suits umu's prefixes (their `pfx` links to the prefix)
  but without the link names no file in Proton's, and Launch Game fails
  with "Game Files Not Found" (error 6001).
- *Status* (root; files in the prefix only through gamerfs): "Its files are
  on <drive>, which has N GB free.", then "The RSI Launcher is installed."
  or "Start Star Citizen in Steam: its first start installs the RSI
  Launcher."; out of reach (above), "It's set up on <drive>." and, with
  tone `warning`, its code's sentence; with tone `warning`, "You picked
  another drive. Star Citizen stays on <drive> until you remove it and add
  it again." when the setting names another drive than the recorded one
  (not when it is empty), and the memory line (also before it is
  installed). Without a setup (no record, or one marked `removed`) only the
  memory line shows. <drive> is "the system drive" or the game drive's label,
  exactly as it is (a label is an identifier: its case is kept, so no
  sentence starts with one).
- *Remove* first marks the record `"removed": true` (atomic; `prefix`,
  `uuid` and the rest kept), before anything that can refuse, with or
  without `purge` and whether or not the purge is done: vosd keeps
  `state.json` when Remove fails (**Remove** above), and the drive it names
  may never come back, so adding Star Citizen again is a new setup either
  way (above). Failing to write the mark is the card's generic reason, and
  nothing else happens. Without `purge` nothing else goes (the shortcut
  leaves steam.json). With `purge`, the recorded prefix on a game drive
  goes, a removed record's too: vapor runs `rm -rf --one-file-system --` on
  it only while the filesystem mounted at its folder has the recorded UUID,
  so a new drive with the old one's name keeps its files while the record
  is the old drive's; otherwise its files stay and the card's
  reason is `files-stay` (`cant-delete` when `rm` fails). Then vapor
  removes `<drive>/VaporOS` when nothing else is in it (`rmdir
  --ignore-fail-on-non-empty`; a failure, such as a drive whose top folder
  is root's, is only logged). On the system drive the
  prefix is the home data area, which vosd's purge deletes; a prefix the
  state does not record is left alone. The remove dialog says the game can
  be more than 100 GB.
- *Not done:* the umu fallback for an Easy Anti-Cheat that fails under
  Steam's runtime (a shortcut without a compatibility tool whose hook runs
  `umu-run` with `PROTONPATH=/usr/share/steam/compatibilitytools.d/proton-cachyos-slr`,
  `GAMEID=umu-starcitizen` and `WINEPREFIX=<prefix>`) is not built: it
  needs a second shortcut (another app id, so its art and Sunshine entry
  change), a Steam Runtime seeded for umu (it otherwise downloads one into
  vapor's home), and a test on hardware that umu shares Steam's `pfx`. The
  launcher's own close-to-quit setting is not seeded either.

## Apps

Apps are Windows games and programs a person adds themself
(`internal/userapps`, installed systems only; the page `/system/apps`): an
installer (`.exe` or `.msi`, multi-part GOG and Inno setups included, as
loose files, a folder such as a repack's, or inside an archive) or a portable
program (one `.exe`, an archive or a folder), uploaded from a browser.
Each app gets its own Proton prefix (never shared) on the system drive or a
game drive, and its own Steam shortcut, owned by `apps`, an owner built into
`vos` (no extension, nothing to mount) and run with Steam's default
compatibility tool, CachyOS Proton. The tile's first start runs the
installer under Proton in the streamed session; VaporOS then looks at what
got installed, and from then on the tile starts the installed program. A
setup the installed program still needs (a runtime, a patch, a mod's
installer) is added to the app later and runs in its prefix the same way
(*Adding a setup*), uploaded or picked from a short list VaporOS downloads
itself (*Ready-made setups*). Not
done: native Linux programs, Steam art, a download from a URL a person gives
or a copy from a USB stick, multi-part archives, UDF-only disc images, `.bin`/`.cue` and
`.mdf` images, encrypted archives, games on several discs, games that check
for their disc and copy protection, 16-bit installers, a per-app Proton or
`UMU_ID`, moving an app to another drive, deleting an installer once its
game is installed, stopping a program from VaporOS.

**Record** (`/var/lib/vos/apps.json`, `config.AppsFile()`; root's, 0644, so
the launch hook reads it as `vapor`; written by vosd only, atomically, at
most 1 MiB, schema 1, unknown fields rejected):
```json
{"schema":1,
 "retired":["apps/aq3x7kd2mwp"],
 "leftovers":[{"disk":"/var/mnt/SATA1TB","uuid":"<fs uuid>","id":"ab2cd3ef4gh"}],
 "apps":[{"id":"aq3x7kd2mwp","key":"aq3x7kd2mwp-1","name":"Heroes of Might and Magic 3","kind":"windows",
          "source":"installer","disk":"/var","uuid":"","files_disk":"/var/mnt/SATA1TB","files_uuid":"<fs uuid>",
          "files":[{"path":"setup_heroes_3_(12345).exe","size":1234567},{"path":"setup_heroes_3_(12345)-1.bin","size":987654321}],
          "installer":"setup_heroes_3_(12345).exe","installers":["setup_heroes_3_(12345).exe"],"checked":"unchecked","damaged":[],
          "state":"ready","error":"","phase":"play",
          "target":"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3 Complete","args":[],
          "candidates":[{"target":"…","workdir":"…","args":[],"label":"Heroes of Might and Magic 3","from":"start-menu"}],
          "used":1987654321,"files_used":988888888,"created":"2026-12-03T10:00:00Z","scanned_at":"2026-12-03T10:40:00Z","installed_at":"2026-12-03T10:40:00Z"}]}
```
- `id`: `^a[a-z2-7]{10}$`, made from `crypto/rand` and never changed; it names
  the app's folder and its routes, and is none that `apps`, `retired` or
  `leftovers` already names.
- `key`: the Steam shortcut's key (`apps/<key>`), the `id` at first. *Add to
  Steam again* makes it `<id>-<n>` (n 1–999, the lowest that passes). Every
  key an app gives up, and every removed app's, goes into `retired` (at most
  4096, the oldest dropped): prepare keeps a shortcut the person deleted as
  `deleted` for good, so a key is never used twice. Before a key is used,
  its app id `crc32("apps/<key>") | 0x80000000` must be none that prepare's
  record holds, none in any account's `shortcuts.vdf` (read through gamerfs)
  and none of another app's key; otherwise n goes up.
- `name`: trimmed, 1–60 characters and at most 128 bytes of valid UTF-8, no
  control characters (prepare takes a shortcut name of up to 128 bytes).
- `kind`: `windows`, the only kind.
- `source`, `files`, `installer`, `installers`: see *Files*; `checked`, `damaged`: see *Checking the files*.
- `added`, `adding`, `ready`: the files of the setups added later, the one
  being received (*Adding a setup*), and which of the added installers
  came from the ready-made list (*Ready-made setups*); each is left out of
  the file while it holds nothing, so an app without them is written as
  before.
- `disk`, `uuid`, `files_disk`, `files_uuid`: see *Places*.
- `state`: `receiving` (files still to come), `unpacking` (an archive is
  being unpacked), `ready`, or `failed` (the unpack failed, or found no
  installer: only removing the app ends it); `unpacking` and `failed` only
  for a source that unpacks. `error`: the code of the last problem (`""`
  when none): `bad-archive`, `udf-disc`, `multi-part`, `unpack-failed`
  (these four only for a source that unpacks), `no-space`, `no-installer`
  (only an `installer-archive` app that is `failed`), `nothing-found`,
  `scan-failed`; the next step that works clears it (choosing a program,
  PUT `target`, or running the installer again clears `nothing-found` and
  `scan-failed`).
- `phase`: `install` while the tile's start runs the installer (a source
  that installs, until an install run left something to start), `play`
  once it starts `target` (a portable source always).
- `target`: the program the tile starts in phase `play`, an `.exe` (case
  aside) relative to the root under `pfx/drive_c/` (not under its
  `windows/`) or, for a portable source only, `files/` (an installing app's
  `target`, `workdir` and candidates are never `files` or below it), each
  component following *Files*, at most 40
  deep, `""` while none is chosen; `workdir`: the folder it starts in, relative to the root
  (`""`: the target's folder); `args`: at most 16 words, each 1–256
  bytes, without `"`, `%` or control characters, passed to it as arguments
  (never through Steam's launch options).
- `candidates`: the last scan's programs, best first (at most 50, and at
  most 64 KiB as JSON: a candidate past that is left out, see *Scan*); `used`: the bytes the root held at the last scan that counted them
  all (before one, the uploads' bytes, or the bytes an unpack wrote);
  `files_used`: a split app's files root's bytes (the uploads' at finish,
  the unpack's after one), else 0. GET `/apps` shows their sum as `used`.
- `scanned_at`, `installed_at`: the last scan, and the last scan after an
  install run (`""` before one); `created`: RFC 3339 UTC.
- `leftovers`: removed apps whose root is still to be moved into the trash
  (at most 256, the oldest dropped, its files then staying; see *Removal*).

An app the first apps release wrote (schema 1 too, without `files_disk`,
`files_uuid`, `installers` and `files_used`) is read with their defaults:
`files_disk` and `files_uuid` its `disk` and `uuid`, source `zip` as
`archive`, an `installer` app's `installers` ranked from its files (*Files*)
with its `installer` first, `files_used` 0; one without `checked` and
`damaged` (before *Checking the files*) with `""` and `[]`. The next write
saves the new shape.

A missing file is no app. A file that cannot be read or parsed is left as it
is: vosd lists no app, changes nothing, keeps `apps` out of `complete` (so
prepare keeps the tiles), logs it, and the `/apps` routes answer 503.

**Files.** `source` is `installer` (one or more files, folders such as a
repack's or a disc's included, among them the installer), `installer-archive`
(one archive with the installer inside), `exe` (one `.exe`), `archive` (one
archive with a portable program inside) or `folder` (a folder's files, at
least one `.exe`). `installer` and `installer-archive` *install* (phase
`install` first); the others are *portable*. `archive` and
`installer-archive` *unpack*. An archive is one file at the top (no `/` in
its path) ending in `.zip`, `.7z`, `.rar` or `.iso` (case aside), not
`setup` (case aside) for `installer-archive`, with no installer named in
the request; a name of a multi-part set's later parts (`.part<N>.rar` with
N ≥ 2, `.r<NN>`, `.<NNN>`, `.z<NN>`, case aside) is refused with "VaporOS
takes an archive in one file. Unpack it on your computer and add the folder
instead." At
most 4096 files, each of a size from 0 bytes, 1 TiB in all. Their names are
kept as they are (Inno and GOG setups find their `-1.bin` parts by their own
names). A path is relative, slash-separated, at most 16 components deep and
4096 bytes long; each component is 1–255 bytes of valid UTF-8 without
control characters or any of `\ / : * ? " < > |`, is not `.` or `..`, does
not start with a dot (the page leaves such files out; vosd uses the dot for
its own names) and does not end in a space or a dot (Windows cannot open
those), and a file's name does not end in `.vos-part` (case aside). No
two paths are the same case aside (Wine looks names up without case), and
no file's path is a folder of another's. Each component of an installer's path also matches
`^[A-Za-z0-9 ._()+\[\]~'-]{1,128}$`: it goes onto cmd's command line, where
`%`, `&`, `^`, `,` and `;` mean something.

`installers` lists the installers an installing app can start, best first,
and `installer` is one of them (both empty for a portable app). For
`installer` they are the `.exe` and `.msi` files (case aside) among `files`
whose path passes the installer rule; `installer` is the request's, 400
when the list does not hold it, else the first, and a request whose files
hold none is 400 `no installer`. For `installer-archive` both are empty
until the unpack, which lists the installers it wrote under `files/setup/`
(at most 8 components, `setup` included; *Unpack*); `ready` then needs one.
The rank (`RankInstallers`; the page's `rankInstallers` ranks the same way,
both tested against `internal/userapps/testdata/rank-installers.json`):
fewer folders deep first; then the name's class, case aside: starting with
`setup`, then `install`, then any other, then `autorun` or `launcher`; then
more parts (files in the same folder named `<stem>-<N>.bin`, case aside,
`<stem>` the installer's name less `.exe`: GOG's game setup before its
DLCs'); then larger; then the path's byte order. At most 50, unique case
aside, and at most 16 KiB as JSON: the rest is dropped. An installing app's
installer can be changed while it is `ready` (PUT `/apps/{id}`
`installer`, one of `installers`). The installers of a setup added later
(*Adding a setup*) follow the app's own in `installers`, for either source
that installs.

**Places.** `disk` is `/var`, the system drive, or `/var/mnt/<name>`, a game
drive `config.json` adopts (`storage.libraries`, mounted there), whose
filesystem is ext4, btrfs, xfs or f2fs (a Proton prefix needs POSIX names
and permissions); any other value is refused. The root is
`/var/home/vapor/.local/share/vaporos/apps/<id>` on the system drive and
`/var/mnt/<name>/VaporOS/apps/<id>` on a game drive, and matches
`^/[A-Za-z0-9/._-]+$` (it goes unquoted onto cmd's command line and into
pressure-vessel's paths), so `<name>` is `[A-Za-z0-9._-]`. `uuid` is the
game drive's filesystem UUID when the app was added (the link in
`/dev/disk/by-uuid` that resolves to the mount's source device; a drive
without one is refused), and `""` on the system drive. The root on a game
drive holds the marker `.vaporos-drive` (the UUID, one line). One judgement,
shared with Star Citizen (`internal/gamedrive`, see Extensions, Star
Citizen, *Out of reach*), says whether an app's files can be used: a game
drive that is not mounted exactly at its folder, with nothing mounted
between it and the root, or that holds another filesystem than `uuid`, is
`drive-not-connected`; on the drive that is there, a marker that is
missing, not a regular file reached without a symlink, or that holds
another UUID is `files-missing`, as is a root on the system drive that is
missing or not a directory reached without a symlink (it has no marker).
vosd makes the root through gamerfs (from vapor's home or the drive's mount
point): the root `vapor`'s 0700, the folders above it and inside it
`vapor`'s 0755, files `vapor`'s 0644.

`files_disk` and `files_uuid` are the files place, taken as `disk` and
`uuid` are, and the same as them unless an installing app keeps its
installer on another drive than the one it installs to (a *split* app;
`files_disk` differs from `disk` exactly when `files_uuid` differs from
`uuid`, and a portable app, which runs from its files, never is). A split
app has two roots: its root in the app place, and its files root,
`<the files place's apps folder>/<id>`, holding `files/` only (and the
marker of its own drive), so the installer's drive can go once the game is
installed. The uploads, finish, the unpack, the installers' list and an
abandoned upload's age judge the files place; the scan, phase `play`,
`.vaporos/` and the start file the app place; phase `install`, the repair
of an add and removal both.

| In the root | What |
| --- | --- |
| `files/` | the uploads, at their paths (in the files root for a split app); `<path>.vos-part` while one is received, `.unpack-<random>/` while an archive is unpacked, and `setup/` an installer archive's contents |
| `pfx/`, `version`, `tracked_files`, … | Proton's: the root is the launch's `STEAM_COMPAT_DATA_PATH`, so pressure-vessel shares all of it with the program |
| `.vaporos/start` | zero bytes, written by vosd when the app is added: the target of the Steam shortcut, which the launch hook always replaces |
| `.vaporos/run.bat`, `.vaporos/vaporos.reg` | the install run's batch and registry files (the launch hook writes them) |
| `.vaporos/installing` | touched by the launch hook at each install run; its modification time starts the end-of-install watch |
| `.vaporos/install.log` | an install run's notes: a line per FitGirl `unarc.dll` `vos apps cls-fix` patched, could not patch, or left as it is (at most 64 KiB, then nothing more is written; see *Launch hook*) |
| `.vaporos/steam-<SteamGameId>.log` | Proton's log of the last install run (`PROTON_LOG`, see *Launch hook*), replaced by the next; vosd never reads it, it is there to tell over ssh why a setup failed |
| `.vaporos-drive` | the marker, on a game drive |

A removed app's root is moved to `.trash-<id>-<unix nanoseconds>` beside it,
in the place's `apps/` folder.

**Adding** (POST `/apps`). vosd checks the body (name, source, files,
installer, a `disk` and a `files_disk` that `places` lists; `files_disk`
defaults to `disk`, and differs from it only for a source that installs,
else 400), then refuses (409, `reason`):
`too-many` while 2 uploads run (apps that are `receiving`, and setups being
added, *Adding a setup*); `no-proton` while Steam's default
compatibility tool is not installed (CachyOS Proton is not mounted: the app
could get no tile); `drive` with the `disk` value that failed while either
place is not `ok`. Then space, on the files place: the files' bytes (twice
the archive's for a source that unpacks: the archive, and at least as much
unpacked), plus what the other uploads on that drive still lack,
plus the reserve (2 GiB on the system drive, `store.ExtReserve`; 1 GiB on a
game drive) must fit in its free space (`statfs` `f_bavail`), else 507
`{"code":"no-space","need","free","disk"}` (`need` without the reserve, `free`
beyond it, as `places` counts it, `disk` the files place). The app place of
a split app has no space rule here: the launch hook checks it when the
installer starts. An apps.json that would pass 1 MiB is
409 `too-many` too. It then records the app (`receiving`;
phase `install` for a source that installs, else `play`) before it makes the root
(`.vaporos/start` and the marker) and, in the files root (the root unless
split, with its own marker), `files/` with the uploads' folders (and each
file of 0 bytes, complete at once); a
failure there removes the app again (as *Removal*) and answers 500. From the
record on, the app has its tile in `steam.json` (see *Steam*). An add that
vosd's stop cut short is mended at vosd's next start: a `receiving` app
whose root is not there, on a drive that is (*Places*), never got its 201
and is removed (as *Removal*), as is a split one whose files root is not
there; one whose roots lack `.vaporos/start` or a marker gets them again.
With either drive away nothing is known, and it waits.

**Uploads** (PUT `/apps/{id}/files/{n}?offset=N`, `n` the file's index in
`files`), in chunks of at most 16 MiB (`Content-Type:
application/octet-stream`, else 415; a larger body 413). `offset` must be the
bytes already received (the size of `<path>.vos-part`, or of `<path>` once
complete), else 409 `{"received":N}`, so a page that lost its place resumes
there; bytes past the file's size are 400. A chunk for an app whose files place's
judgement (*Places*) fails is 409 `{"reason":"drive-not-connected"}` or
`files-missing`, so no byte lands in the empty mount point a game drive
leaves, and one that comes while the app's folder is still being made, or
that waited behind a finish, 409 `{"reason":"busy"}` (behind a removal,
410). What each file received is read from the drive only after the
place's judgement, so a drive that is not there never reads as 0 bytes
received. A file already complete at its path is never opened again: a
chunk for it is 409 `{"received":<its size>}`. Its body is read within 2
minutes (else 408, and the page sends it again), so a stalled chunk never
holds the app's upload lock. vosd writes through
`gamerfs.OpenWriteAt` (`vapor`'s, 0644, with `gamerfs.NoMkdir()`: a folder
that is gone is 409 `files-missing`, never made) at the offset, then checks the
drive (`statfs`): on `ENOSPC`, or when less than the reserve is left, it
truncates the file back to `offset` and answers 507 `{"code":"no-space"}`.
A file whose bytes are all there is fsynced and renamed to its path
(`gamerfs.Rename`); a `.vos-part` that holds every byte but was never
renamed (the rename failed, or vosd stopped first) is renamed by the next
chunk for that file or by finish. The answer is `{"received":N}`. Each chunk is web-UI
activity (an `Authed` request), and idle shutdown counts `receiving an app`
as busy for 3 minutes after the last one. An app that receives nothing for 7
days (the newest modification time of its uploads, `.vos-part` or
complete, else `created`) is removed (*Removal*); an app whose files drive is not
connected, or whose files' times cannot be read, is kept until they can.
POST `/apps/{id}/finish`, once every file is complete at its path (else 409
`{"reason":"incomplete"}`, or the files place's `drive-not-connected` or
`files-missing`), sets `used` (a split app's `files_used`) to the uploads'
bytes and makes an `installer` app `ready` in phase `install` (and checks
its files, *Checking the files*), scans an `.exe` or a folder (`ready`,
*Scan*) and unpacks an archive (`unpacking`, then *Unpack*, then *Scan*
for `archive`, or *Checking the files* for `installer-archive`).

**Adding a setup** (POST `/apps/{id}/setup`). An app that installs and is
`ready` takes further setups, one at a time: an installer the installed
program still needs, with the files beside it. Each goes into a folder of
its own in the files root, `files/added-<n>/` (n 1–999), and runs like the
app's own installer: in the app's prefix, at the tile's next start. The
record keeps them apart from `files`:
```json
"added":[{"path":"added-1/MicrosoftEdgeWebview2Setup.exe","size":1634520}],
"adding":{"files":[{"path":"added-2/windowsdesktop-runtime-8.0.11-win-x64.exe","size":58203432}],
          "installer":"added-2/windowsdesktop-runtime-8.0.11-win-x64.exe","created":"2026-12-05T10:00:00Z"}
```
- `added`: the files of every setup that was added, each path under an
  `added-<n>/` folder and following *Files*, unique case aside; at most
  4096 with `adding`'s, 1 TiB in all. None of `files` is in such a folder
  (case aside).
- `adding`: the one setup being received, only on a `ready` app: `files`
  by the rules of an `installer` source, all in one `added-<n>/` folder
  that `added` does not use, `installer` the `.exe` or `.msi` among them
  that will run, `created` RFC 3339 UTC. The app stays `ready` and keeps
  its phase, its installer and its tile's start while it receives.

The request is `{"files":[{"path","size"}],"installer"?}`, the paths
relative to the setup (so at most 15 components deep), `installer` one of
them. vosd answers, in this order: 404; 400 for a portable app; 409
`{"reason":"not-ready"}` unless the app is `ready`; 409 `adding` while it
has one; 400 for files or an installer that break the rules of an
`installer` source (as POST `/apps`: with no `installer`, the best ranked
one; no installer among them is 400, so an archive alone is refused), for
more than 4096 added files, or when `installers` cannot take one more; 409
`busy` while a job or another change of the app runs; 409
`drive-not-connected` or `files-missing`, the files place's judgement; 409
`too-many` while 2 uploads run, apps receiving and setups being added
counted alike (POST `/apps` counts them the same way), or when apps.json
would pass 1 MiB; 507 `{"code":"no-space","need","free","disk"}` by POST
`/apps`'s rule on the files place (the setup's bytes, plus what the other
uploads on that drive still lack, plus the reserve). The folder is the
lowest `added-<n>` that no path of `files`, `added` or `adding` is in
(case aside) and that is not on the drive: a folder a cancelled setup
could not delete keeps its name. vosd records `adding`, then makes the
folders (and each file of 0 bytes) as `vapor`'s; a failure there drops
`adding` again and answers 500. One whose folders vosd's stop cut short
gets them again at vosd's next start, on a drive that is there. The answer
is 201 with the app.

Its files arrive as *Uploads* describes, through PUT
`/apps/{id}/setup/files/{n}?offset=N` (`n` the index in `adding.files`)
with the same answers; without a setup being added it is 409
`{"reason":"no-setup"}`. PUT `/apps/{id}/files/{n}` stays the app's own
files'. POST `/apps/{id}/setup/finish`, once every file is complete at its
path (else 409 `incomplete`, or the files place's code; `busy` as above):
the files join `added`, `adding` goes, the setup's installers join
`installers` after those already there (the one chosen first, the others
as far as the limits of *Files* take them), `installer` becomes the chosen
one, the app is in phase `install` with `error` `""`, and `used` (a split
app's `files_used`) grows by the setup's bytes. `target`, `workdir`,
`args` and the candidates stay. An app with no setup being added is
answered as it is. DELETE `/apps/{id}/setup` cancels: `adding` goes (409
`no-setup` without one, `busy` while a change runs; a chunk under way ends
first), and on a files drive that is there vosd deletes each of its files,
their `.vos-part` and then their folders, deepest first, through gamerfs
(`gamerfs.Remove`, `gamerfs.RemoveDir`: no symlink followed, a folder that
is not empty stays). A setup that receives nothing for 7 days (as an app,
*Uploads*, from `adding.created`) is cancelled the same way; the app
stays.

The tile's next start then runs the added installer (*Launch hook*), and
the end of that run is watched and scanned as any install run (*End of an
install run*), where a program picked before stays picked. Afterwards the
app is in phase `play` again; *Run the installer again* runs the last
setup added, and the installer select offers every one, the app's own
included. An added setup is no part of the check of the files (*Checking
the files*): adding one starts no check and leaves `checked` as it is,
though a check that runs later reads a list among its files as any other
below `files/`.
Removing the app removes them with it; a setup that was added is not
removed on its own.

**Ready-made setups.** A short list of vendors' installers that Windows
programs commonly ask for is built into `vos` (`internal/userapps/ready.go`),
so nobody has to find and upload them. An entry is `id` (lowercase words
joined by `-`, at most 40 characters), a name and a sentence for the
control center, the installer's file name (an `.exe` by the installer
rule), its `https` URL at the vendor, its size, its SHA-256, and the
arguments that make it install without asking (each `/` and lowercase
letters). Nothing of a vendor's is in the image: the file is downloaded
when a person picks the entry, and is taken only with exactly that size
and SHA-256, so a file the vendor replaced is refused until a later
VaporOS names the new one. An entry is listed only once its installer was
seen to finish under CachyOS Proton. The list:

| `id` | What | Arguments |
| --- | --- | --- |
| `dotnet-desktop-8` | .NET Desktop Runtime 8 (x64) | `/install /passive /norestart` |
| `dotnet-desktop-10` | .NET Desktop Runtime 10 (x64) | `/install /passive /norestart` |
| `vcredist-x64` | Visual C++ 2015–2022 Redistributable (x64) | `/install /passive /norestart` |
| `vcredist-x86` | Visual C++ 2015–2022 Redistributable (x86) | `/install /passive /norestart` |
| `webview2` | Microsoft Edge WebView2 Runtime (x64, standalone) | `/silent /install` |

POST `/apps/{id}/setup` with `{"ready":"<id>"}` and neither `files` nor
`installer` (400 with either, or for an id the list does not have) adds
one as *Adding a setup* does, by the same rules and refusals in the same
order, with the entry's one file as the setup's files and its installer:
`adding` records `"ready":"<id>"` beside them, and counts as an upload
(`too-many`, `no-space`). No browser sends its bytes: PUT
`/apps/{id}/setup/files/{n}` is 409 `no-setup` for it, and POST
`/apps/{id}/setup/finish` answers the app as it is. vosd instead runs `vos
apps fetch --files-root R` as `vapor`, within 2 hours, as a job (`job`
`{"kind":"fetch","bytes","total"}`, busy for idle shutdown):
- the command takes the URL, size and SHA-256 from its own list by
  `adding.ready`, never from an argument (exit 2 for an app with no
  ready-made setup being added, or one this `vos` does not list);
- it writes `<file>.vos-part` in the setup's folder, which vosd made (it
  makes none: a drive that went leaves no folder), going on from what the
  part holds with a `Range` request; a server that answers the whole file
  starts it over, and a part longer than the file is cut to nothing;
- only `https`, redirects included (at most 5), no proxy, `User-Agent:
  VaporOS`; a download that brings nothing for a minute ends;
- before it downloads, less free space in the files place than the
  reserve plus what is still to come is `no-space`;
- a size the server states that is not the entry's, or a range it answers
  other than the one asked, is `mismatch` before a byte of it is kept;
  then the whole part is read and hashed, and one that is not the entry's
  size and SHA-256 is deleted, `mismatch`;
- anything else that fails is `fetch-failed` (the part stays for the next
  try), or the files place's code;
- its progress is `{"bytes","total"}` lines on stderr, as *Unpack*'s, and
  its answer `{}`.

Once it succeeds vosd completes the file and adds the setup as POST
`/apps/{id}/setup/finish` does, and records which entry the installer came
from: `"ready":{"<path in added>":"<id>"}` on the app (each key an
installer among `added`). A download that fails is said in GET `/apps` as
`adding.error` (`fetch-failed`, `mismatch` or `no-space`; anything else is
`fetch-failed`) until POST `/apps/{id}/setup/fetch` tries again, from what
the part holds (409 `no-setup` when no ready-made setup is being added,
`busy` while it downloads), or DELETE `/apps/{id}/setup` cancels it, which
stops a download that runs first, as removing the app does. Why it failed
is kept in memory only. vosd's stop, or a files drive that is not there,
is no failure: the download goes on at vosd's next start, or when the
drive is back, unless it had failed. An `adding.ready` this `vos` does
not list (a list that lost it) is cancelled then. A setup that receives
nothing for 7 days is cancelled as any other.

The install run of an installer that `ready` names adds the entry's
arguments after it (*Launch hook*), so it installs by itself, with its
progress window or none; an id this `vos` does not list adds nothing. The
end of the run is watched and scanned as any other.

**Unpack** (`vos apps unpack --files-root R --archive=REL`, as `vapor`,
within 30 minutes plus a minute per started GB of the archive, at most 12
hours). It first sets its `oom_score_adj` to 1000, nice 10 and best-effort
I/O priority 7, which its children inherit, so a game loading from the same
disk goes first. It opens the archive without following a symlink (a
regular file only) and checks its first bytes against its extension
(`.zip`: `PK\3\4` or `PK\5\6`; `.7z`: `7z\xBC\xAF\x27\x1C`; `.rar`: RAR 4's
or 5's signature; `.iso`: an ISO 9660 volume descriptor, `CD001`, in
sectors 16–31): a mismatch is `bad-archive`, as is any file whose first 32
KiB hold `#mtree` (libarchive reads such a file as a list of other files to
pack), and an `.iso` whose first bytes are a text line (printable ASCII,
tabs and carriage returns up to the first newline, an empty line too) or
the signature of a stream one of libarchive's filters reads (gzip,
compress, bzip2, xz, lzma, zstd, lz4, lzip, lzop, lrzip, grzip, rpm,
uuencode's `begin ` and base64's `begin-base64 `): an image's system area
is free-form, and libarchive reads either as such a list before it looks
for ISO 9660. One part of a multi-part set is `multi-part`: a zip whose end of
central directory (or zip64 locator) names another disk, a 7z whose next
header lies past the file's end, a RAR whose main header has the volume
flag. An `.iso` without an ISO 9660 descriptor but with UDF's (`BEA01`, then
`NSR02` or `NSR03`) is `udf-disc`.

Everything is written into `files/.unpack-<random>/`, then fsynced and
renamed, once everything is on the disk, to `files/<the archive's name less
its extension and a trailing .part<N>>` for `archive` (trailing spaces and
dots dropped; `unpacked` when that leaves no name the rule of *Files*
takes) and to `files/setup` for `installer-archive` (its one top folder
instead, when everything is in one, as a repack zipped with its folder
is); a destination of that name, left by a run cut short, is replaced.
The archive is then deleted.

A `.zip` whose entries are all stored or deflated is read with Go's
`archive/zip`, every entry checked before anything is written. Any other
zip, a `.7z`, a `.rar` and an `.iso` go through bsdtar (libarchive):
`unpack` starts `/proc/self/exe apps bsdtar` (`apps bsdtar --zip` for a
zip) with the archive open as fd 3, stdin `/dev/null`, the environment
`LC_ALL=C.UTF-8` only, in `/`, in a session of its own, killed with the
thread that started it. That re-exec limits its address space to 4 GiB, its
descriptors to 64 and core files to none, sets no_new_privs, confines itself
with Landlock (the best ABI the kernel has, up to 6: of the filesystem,
reading and running `/usr` and reading `/etc/ld.so.cache` and the
archive's file only; no TCP from ABI 4, no abstract Unix socket and no
signal outside it from ABI 6) and a seccomp filter that refuses `socket`,
`socketpair`, `connect`, `bind` and `ptrace` (EPERM; a call of another
architecture kills it), and execs `/usr/bin/bsdtar -c -f - --format pax
@/dev/fd/3`, a fixed command line no byte of the person's reaches, with the
environment `LC_ALL=C.UTF-8`, and for a zip also
`TAR_READER_OPTIONS=zip:hdrcharset=CP437` (a name without the UTF-8 flag is
code page 437; flagged names stay UTF-8). Without Landlock the re-exec
runs no bsdtar (exit 125, as when any part of its sandbox cannot be set
up): `unpack` writes one line saying so to stderr, which vosd logs, and
fails with `unpack-failed`, so only a zip Go reads unpacks there. It reads bsdtar's stream with Go's `archive/tar`, checking
each entry as it arrives: names as for zip, `./` dropped from their start
and an image's root (`.`) skipped; a file or a folder only, a hard link
written as a copy of a file this unpack already wrote, anything else
`bad-archive`; folders made as they are needed (7z sends them after their
files); modes, owners and extended attributes never applied. bsdtar's
stderr is kept (at most 16 KiB) and logged. Success is the stream's end,
bsdtar's exit 0 and an empty stderr; anything else is `bad-archive` (a
damaged, encrypted or unsupported archive), except the re-exec's exit 125
and a stream the time limit cut short (`unpack-failed`). A refusal kills bsdtar and
waits for it before `.unpack-*` goes. An `.iso` whose descriptors named UDF
and of which less than half the image's bytes were written is `udf-disc`
(its ISO 9660 tree is a stub; a bridge disc passes).

On both paths a `\` in an entry's name separates folders, as older Windows
tools write it, and a zip name that is not valid UTF-8 is read as code page
437, as the zip format says. Entries under `__MACOSX/` and those with a
component that starts with a dot are skipped (and still counted). It
refuses (`bad-archive`) an encrypted entry, an absolute name or one with
`..`, a component that breaks the rule of *Files* (up to 32 components
deep), two names that are the same case aside, a symlink, a device or any
entry that is neither a file nor a folder, a file whose path is a folder of
another entry, more than 100 000 entries, more than 200 000 folders, more
than 64 MiB of names, and more bytes written (for a zip, than the central
directory declares) or read than 4 × the archive's size + 64 GiB; more
bytes than the drive's free space less the reserve is `no-space`. Files are
written 0644 and folders 0755 (no execute bits), with the archive's
modification times, none later than now. Its progress lines are the bytes
written of the bytes declared for a zip, and bsdtar's read position in the
archive (`/proc/<pid>/fdinfo`) for the others, or `{"bytes":<written>,"total":0}`
when that cannot be read. It prints the bytes written and, for
`installer-archive`, the installers among the files it wrote under
`files/setup/` (ranked as in *Files*).

A failed unpack removes `.unpack-*` (as does the next unpack) and keeps
the archive; the app is `failed` with that code (`unpack-failed` for any
other failure, the time limit included). An unpack that vosd's stop cut
short, or whose drive was not connected (before or during it: the
command's `drive-not-connected` or `files-missing`), stays `unpacking` and
runs again at vosd's next start or once the drive is back (when the
connected drives change). An archive already gone from a drive that is
there (after the files place's judgement) was unpacked: `archive` is
scanned, and for `installer-archive` `vos apps installers` (within 60 s)
lists `files/setup/` again (regular files, no symlink followed, at most 8
components and 100 000 entries). vosd keeps from either list only the
installers the rules of *Files* take, ranked and capped: an
`installer-archive` app is then `ready` in phase `install` with the first
as `installer` (and its files are checked, *Checking the files*), or
`failed` with `no-installer` when none is left; `used`
(a split app's `files_used`) becomes the bytes written, and an `archive`
app is `ready` and scanned (*Scan*).

**Checking the files** (`vos apps verify --files-root R`, as `vapor`,
within 2 hours plus a minute per started GB of the files, at most 24 hours:
the uploads' bytes, or for `installer-archive` the larger of those and the
bytes the unpack wrote). An installing app's files may carry MD5 lists, as
FitGirl's repacks do (`MD5/fitgirl-bins.md5`), so a part that a download or
a copy damaged is found before its setup fails half way. The command first
sets its `oom_score_adj` to 1000, nice 19 and the idle I/O class, so it never
slows a game. A list is a regular file named `*.md5` (case aside, not
starting with a dot, at most 1 MiB, no symlink followed) in `files/` or at
most 2 folders below it, at most 16 of them. Each line is `<32 hex digits>
*<path>` or `<32 hex digits>  <path>` (a CRLF, a UTF-8 BOM at the list's
start and trailing spaces dropped); blank lines, lines starting with `;` or
`#` and any other line are skipped. `<path>` is relative to the list's
folder, `\` or `/` separating folders, `..` taking a folder back but never
above `files/` (a line that would is skipped), each component found as it is
or else the one match case aside (as *Scan* finds names), no symlink
followed. A listed file that is not there, or not a regular file, is skipped
(a repack's optional parts may be left out); a file listed twice counts once,
by its first line; at most 100 000 files. Up to 4 files are hashed at once,
with `{"bytes":N,"total":N}` progress lines on stderr at most once a second.
A file that cannot be read counts as damaged, unless the files place's
judgement fails once the files are hashed (judged again a moment later
when it still holds): then it refuses that `drive-not-connected` or
`files-missing` (a drive lost during the check), as *Unpack* does. It prints `checked` `ok` (every
file it hashed matched), `damaged` with `damaged` the paths that did not,
relative to `files/` and spelled as on the disk (sorted, at most 50), or
`unchecked` (no list, or no listed file there), and the `files` and `bytes`
it hashed. It refuses `verify-failed` for anything else (the time limit
included), and the files place's `drive-not-connected` or `files-missing`.

vosd records `checked`: `""` (never checked), `ok`, `damaged` or
`unchecked`, and `damaged`: the paths, each following the rule of *Files*,
at most 50 and 16 KiB as JSON (`[]` unless `damaged`); only an installing
app is ever checked, a portable one keeps `""` and `[]`. It runs the check:
at finish of an `installer` app whose files hold a `.md5` file (case aside,
at most 1 MiB, at most 2 folders deep; one without is `unchecked` at once,
without the command); once an `installer-archive` app's unpack made it
`ready` (the command finds the lists in `files/setup/`); on POST
`/apps/{id}/verify` (*Check files again*, after a file was replaced over
ssh, say), which sets `checked` to `""` and `damaged` to `[]` first (for an
`installer` app whose files hold no `.md5` file, `checked` is `unchecked`
at once instead, without a job or the command); and at
vosd's start and whenever the connected drives change, for each `ready`
installing app in phase `install` whose `checked` is `""` (a check cut
short, or an app added before checks existed), as after a PUT
`/apps/{id}` that puts such an app in phase `install`. While it runs, the app's
`job` is `{"kind":"verify","bytes","total"}`. A check that fails
(`verify-failed`, or an answer vosd cannot take) records `unchecked`; one
that vosd's stop, a removal or the files place's judgement cut short
records nothing and runs again. In phase `install` the launch hook refuses
`damaged` while `checked` is `damaged`, and `verifying` while it is `""`
(*Launch hook*); the card names the first damaged file and asks the person
to remove the app and add it again with a fresh copy. The page offers
*Check files again* on the card for `damaged` and, in phase `install`,
while `checked` is `""`, and in Details for any other checked state except
`unchecked`; an app recorded `unchecked` offers it in Details only when a
check could find a list (an `installer-archive` app, whose lists sit in
`files/setup/`, or an `installer` app whose files hold a `.md5` file), so a
check that failed can run again.

**Scan** (`vos apps scan`, as `vapor`, within 60 s, at most 20 000 entries
looked at, 12 folders deep below each source, never following a symlink;
each source is walked level by level, a folder's files before its
subfolders, so a large data folder does not use up the entries before the
programs beside it).
The sources, in rank order (`from`):
1. `start-menu`: the `.lnk` files under `pfx/drive_c/ProgramData/Microsoft/Windows/Start Menu/Programs/`
   and `pfx/drive_c/users/steamuser/AppData/Roaming/Microsoft/Windows/Start Menu/Programs/`;
2. `desktop`: those in `pfx/drive_c/users/steamuser/Desktop/` and `pfx/drive_c/users/Public/Desktop/`;
3. `files`: the `.exe` files under `files/`, for a portable source only (an
   installing app's files are its setup, never what its tile starts);
4. `program-files`: the `.exe` files under `pfx/drive_c/Program Files/` and
   `pfx/drive_c/Program Files (x86)/`;
5. `drive-c`: the `.exe` files under the other folders of `pfx/drive_c/`
   (not `windows/`, `users/`, `ProgramData/`, `Program Files/` or `Program
   Files (x86)/`, case aside), where setups such as FitGirl's (`C:\Games\`)
   and GOG's (`C:\GOG Games\`) install. It has bounds of its own (10 000
   entries, 8 folders deep from `pfx/drive_c/`, on the root's filesystem
   only), and running out ends this source only. Within it the shallowest
   program of each top folder ranks before the deeper ones.

A `.lnk` (at most 64 KiB, read by a pure-Go MS-SHLLINK reader) gives its
target from LinkInfo's `LocalBasePath` (with `CommonPathSuffix`), else its
`RelativePath` from the `.lnk`'s folder, and its `WorkingDir` and
`Arguments`, each ending at its first NUL (Inno Setup writes no arguments
as one NUL); Wine writes LinkInfo in the code page only, read as Windows-1252
(the image's `LANG=en_US.UTF-8`), where a `?` (no Windows name has one)
stands for a character the code page could not hold and matches any one
character of the one name that fits, else nothing; `C:\` maps to `pfx/drive_c/`, and so does `D:\` while
`pfx/dosdevices/d:` is the symlink to `../drive_c` the launch hook makes; `Z:\` maps to `/` (which must lead
into the root), `..` is taken back by name and never above the drive's
top, each component found as it is or else the one match case aside, and
the paths kept are spelled as on the disk. A target that is not a
regular `.exe` inside the root, on another drive letter, or whose arguments
(split as Windows splits a command line) break the rule of `args`, gives
nothing, as does a working folder that is no folder in the root (the
program's folder then). Left out everywhere: names (case aside, of the program and of the `.lnk`) `unins*`, `uninstall*`,
`vcredist*`, `vc_redist*`, `dxsetup*`, `dxwebsetup*`, `directx*`, `dotnet*`,
`ue4prereqsetup*`, `ueprereqsetup*`, `oalinst*`, `physx*`,
`windowsdesktop-runtime*`, `ndp4*`, `easyanticheat*`, `beservice*`,
`crashreportclient*`, `crashpad_handler*` and `*crashhandler*`, anything
under `pfx/drive_c/windows/`, in the `.exe` sources the folders (case
aside) `_redist`, `_commonredist`, `redist`, `redistributables`, `directx`,
`__installer`, `easyanticheat` and `battleye` at any depth, the folders
`Internet Explorer/`, `Windows Media Player/`, `Windows NT/` and `Steam/`
(case aside) right below `pfx/drive_c/Program Files/` and `pfx/drive_c/Program
Files (x86)/`, where Wine puts its stub programs and Proton its `steam.exe`,
and the app's own installer. Each program with its arguments is listed
once, at its best rank (a shortcut that starts it with other arguments, a
"Safe Mode" one, is a choice of its own); within a rank, what was modified
after `.vaporos/installing` comes first (for a shortcut the `.lnk`, since
setups keep their programs' build times), then fewer arguments, then by the
`.lnk`'s or the program's path.
`label` is the `.lnk`'s name, else the program's, less its extension;
`workdir` the `.lnk`'s working folder, else the program's folder. The scan
also counts `used` (the blocks of every file and folder under the root, a
file with several links once, never leaving its filesystem), left out when
the time ran out first; when the time runs out sooner, it prints what it
found by then. `--check REL` judges
one program a person typed: a regular `.exe` under `pfx/drive_c/` or, for
a portable app, `files/` (not under `pfx/drive_c/windows/`), its path following *Files*,
reached without a symlink (found case aside as above), as
`{"candidate":{…,"from":"typed"}}` with its folder as `workdir`, else
`not-a-program`. vosd keeps the candidates and `scanned_at` (and `used`
when counted). It picks a program on its own only when that is
unambiguous: after an install run, when exactly one `start-menu` candidate
was modified after the run began (with none, exactly one `start-menu`
candidate at all; with no `start-menu` candidate, exactly one `desktop`
candidate modified after the run began, which is all FitGirl's setups
leave), and for a portable app when exactly one candidate
exists; otherwise the card asks the person to choose (PUT `/apps/{id}`
`target`, a candidate's or one `--check` passes). A scan with no candidate
sets `error` `nothing-found`; scan's own failure is `scan-failed`, as is a
result that does not fit in apps.json (it is then recorded without
candidates, so the scan is not run again for it).

**Steam.** Each app has one shortcut in `steam.json` from its record on (see
Extensions, Steam, *Desired state*): `exe` `<root>/.vaporos/start`,
`start_dir` the root, `compat_tool` the default compatibility tool, no art.
Only adding, renaming and removing an app and *Add to Steam again* change
`steam.json`, and each such change is a person's request for a Steam
restart (see Units, *Steam restart*); what the tile starts never is, so
choosing a program or arguments restarts nothing. While the default tool
is not installed no app is listed and `apps` is not `complete`, so prepare
keeps the tiles as they are. A new tile shows once Steam restarts: the card
says "Shows in Steam once Steam restarts" while its `steam.status` is
`pending`, and the page offers **Restart Steam** (POST
`/apps/restart-steam`), whose dialog warns that Steam reloads and the
picture goes dark for a moment, and says that Steam's own power menu has
*Restart Steam* too. `steam.status` (GET `/apps`) is, from prepare's record:
`added` with its `gameid` when prepare recorded the shortcut and did not
mark it deleted (where accounts differ, the id VaporOS gave it, else the
lowest account's, as Sunshine's apps.json takes it); else `deleted` when
the record marks it deleted (the person removed the tile in Steam: *Add to
Steam again* gives it a new key, and so a new tile); else `pending` while
`steam.json` lists it, and `off` when it does not (no CachyOS Proton). Every
app's tile also gets a Moonlight entry once its game id is recorded (Units,
Sunshine's `apps.json`). POST `/apps/{id}/start` starts an app's tile in the
stream that runs: with `added`, while a session runs, it runs `vos session
launch steam://rungameid/<gameid>` as `vapor`.

**Launch hook** (`vos ext launch --shortcut apps/<key>`, as `vapor`; the
dispatcher runs it for the built-in owner without the boot report). It reads
apps.json (no symlink followed, at most 1 MiB; one it cannot read is
`hook-failed`) and finds the app whose `key` is the shortcut's, then,
changing nothing when it refuses (the dispatcher's record carries the code
and the key):
1. a key `retired` holds, or none, is `app-removed`; a `receiving` app is
   `not-ready`, an `unpacking` one `unpacking`, a `failed` one `app-failed`;
   then the place's judgement (*Places*): `drive-not-connected` or
   `files-missing` (of the app place). The roots come from apps.json, never
   from the command.
2. The command must hold an argument whose base name is `proton`, followed
   by `waitforexitandrun` and at least one more argument, else `no-proton`
   (the tile runs without Steam's compatibility tool). The argument it
   replaces is the one after the verb equal to `<root>/.vaporos/start`, else
   the last; the arguments after it stay.
3. It sets `STEAM_COMPAT_DATA_PATH=<root>` (Proton's prefix is `<root>/pfx`)
   and `GAMESCOPE_WSI_FORCE_BYPASS=1` (as Star Citizen's hook does) in the
   program's environment.
4. Phase `install`: while `.vaporos/installing` is newer than
   `scanned_at` (the last install run has not been scanned yet, the
   end-of-install watch's own condition) it refuses `setting-up`, so a
   start right after an installer ends never runs it again. For a split
   app the files place is judged too: `installer-not-connected` or
   `installer-missing`. Then `checked` (*Checking the files*): `damaged`
   refuses `damaged`, and `""` refuses `verifying` (the check runs, or
   waits for vosd's start or the drive). Less free space in the app place than its reserve
   plus the uploads' bytes is `no-space`. An installer among `added`
   (*Adding a setup*) skips the `checked` rule, which is about the app's
   own files, and counts the bytes of its own `added-<n>/` folder's files
   in place of the uploads'; one that `ready` names takes its entry's
   arguments after it (*Ready-made setups*). A files root that breaks the
   root's pattern, or an installer path that breaks the installer rule, is
   `hook-failed`; an installer that is not a regular file reached without
   a symlink under `<files root>/files/` is `installer-missing`. It writes `.vaporos/vaporos.reg` (Star Citizen's,
   REGEDIT4, `NoTrayItemsDisplay`=1, so a program that closes to the tray
   quits) and `.vaporos/run.bat`, CRLF, each replaced only when it differs,
   and touches `.vaporos/installing` (made when missing; any of this failing
   is `cant-write`). Then it makes `pfx/dosdevices/d:` a symlink to
   `../drive_c` (the folders made when missing, 0755, no symlink followed)
   unless the prefix has a `d:` already: a setup that installs to the
   first disk that is not the system's (FitGirl's `<drive>:\Games\<name>`)
   finds only `Z:` otherwise, which is `/` in Proton's container, held in
   memory and gone with the run, and with `D:` its default folder is on
   the app's own drive. Proton makes a new prefix around a `dosdevices/`
   that is there already. A failure is logged and the run goes on.
   `run.bat` is fixed text, with nothing of the person's in
   it:
   ```
   @echo off
   reg import "%~dp0vaporos.reg"
   start "" /wait %*
   exit /b 0
   ```
   The argument becomes `C:\windows\system32\cmd.exe`, `/c`,
   `Z:<root, / as \>\.vaporos\run.bat`, then for an `.msi` (case aside)
   `C:\windows\system32\msiexec.exe`, `/i`, `Z:<files root>\files\<installer, / as \>`,
   and otherwise `Z:<files root>\files\<installer, / as \>` (the files
   root is the root unless split). `Launch.Dir` is the installer's folder.
   For a split app it adds `<files root>/files` to `STEAM_COMPAT_MOUNTS`
   (`:`-separated, empty elements dropped, never twice), so
   pressure-vessel's container shares that drive (its defaults name
   `/mnt`, not `/var/mnt`); phase `play` never sets it. It sets
   `PROTON_LOG=1` and `PROTON_LOG_DIR=<root>/.vaporos`, so Proton writes
   `steam-<SteamGameId>.log` there (replacing the last run's); phase `play`
   sets neither. Last, it starts `vos apps cls-fix --root <root> --watch
   <its own pid>` (`/proc/self/exe`, as `vapor`) detached: in a session of
   its own, in `/`, stdin, stdout and stderr `/dev/null`, the environment
   `LC_ALL=C.UTF-8` only, never waited for. Its pid becomes the tile's
   command once the dispatcher execs it. A failure to start it is written
   to stderr and the install run goes on.

   *FitGirl's unarc.dll.* A FitGirl setup unpacks with FreeArc's
   `unarc.dll` (32-bit), which sizes its buffers by reserving ever larger
   blocks of address space: a binary search from 0 to 4 GiB per block,
   summed over every block of 10 MiB or more, each held while the next is
   sought. Under Wine the search can end on a try that failed, holding
   nothing, so the sum finds the same block again until the thread's
   stack overflows, and the setup stays at 0% (its log: thousands of
   `allocate_virtual_memory out of memory`, then
   `EXCEPTION_STACK_OVERFLOW`); its midpoint `(lo+hi)/2` also overflows
   when a setup that may use 4 GiB reserves 2 GiB. Inno writes it into
   `%TEMP%\is-<…>.tmp\` under a second before it loads it. So `cls-fix`
   looks every 500 ms, and 20 ms after inotify reports a file in one of
   these folders written and closed, moved in or made (Linux; a watch on
   each folder it looked in), in the root's
   `pfx/drive_c/users/steamuser/AppData/Local/Temp/`,
   `pfx/drive_c/users/steamuser/Temp/` and `pfx/drive_c/windows/temp/`
   (when there, exact names, no symlink followed) and in each folder
   directly in them (at most 4096 names each), and patches each
   `unarc.dll` there (case aside; a regular file of at most 16 MiB,
   reached without a symlink, not waiting for it to settle: Inno writes it
   front to back) where its bytes are exactly these, in place (`pwrite` on
   a descriptor opened `O_NOFOLLOW` relative to the folder's), and
   nowhere else: in the search, both copies of `lea eax,[ebp+edi];
   mov ebx,eax; shr ebx,1` become `mov ebx,ebp; add ebx,edi; rcr ebx,1;
   nop` (the carry kept) and its loop's end tries `lo` again after a
   failed try (it ends holding its block unless `lo` fails too), and the
   sum stops at a block it does not hold (`xor eax,eax; cmp [esi],eax;
   je`, then the size test as `cmp word [esi+6],0x9f`). On Windows, where
   the search always ends holding its block, the patched code gives the
   same numbers. An `unarc.dll` with none of these bytes, once unchanged
   for 1 s by its `ctime`, is noted and left as it is; one patched
   already is done (the next look skips a file until it changes).
   Nothing else is ever written: not the setup, the uploads, or the CLS
   plugins' DLLs and helpers (`cls-<m>.dll`, `cls-<m>_x64.exe`,
   `cls-<m>_x86.exe`), whose helper names its file mappings `Global\…`
   and whose DLL takes that `Global\` from the setup (an `Init_MapFile_`
   mapping), so the pair meets under Wine as it is. It exits once PID is
   gone (no `/proc/<PID>/stat`, a zombie, or another start time than when
   it began), once it is all that is left of the run, after 12 hours, or
   on SIGTERM. *All that is left:* Steam starts the tile under its reaper,
   which adopts every process of the run, `cls-fix` too, and ends only
   once all of them have, so a watcher that waited for PID alone would
   keep the tile running for those 12 hours. Every 500 ms it counts PID's
   children other than itself (`/proc/<n>/stat` whose parent is PID,
   zombies aside); once there has been one and there has been none for 3
   s, it exits. It appends a line per
   `unarc.dll` it patched, could not patch, or left as it is, to
   `.vaporos/install.log` (opened `O_APPEND`, no symlink followed; at most
   64 KiB, then it writes no more).
5. Phase `play`: without a `target` it refuses `choose-program`, and with a
   target that is not a regular file reached without a symlink
   `program-missing`. The argument becomes `<root>/<target>` (a Unix path,
   as Star Citizen's launcher is), followed by each of `args` as an
   argument of its own; `Launch.Dir` is `<root>/<workdir>`, or the target's
   folder when `workdir` is `""` or no folder.

The person reads its sentence (see Extensions, Steam, *Dispatcher
messages*), with `<name>` the app's name and `<drive>` "the system drive"
or the game drive's label (a record without a key, or an apps.json vosd
cannot read, reads "the app" and "its drive"). The dispatcher's own
`hook-failed` is worded by key too:

| Code | Sentence |
| --- | --- |
| `app-removed` | "This app isn't in VaporOS any more. Its tile goes once Steam restarts." |
| `not-ready` | "<name> is still uploading. Finish its upload in VaporOS first." |
| `unpacking` | "VaporOS is still unpacking <name>. Start it again in a moment." |
| `app-failed` | "<name> couldn't be set up. Check it in Apps in VaporOS." |
| `drive-not-connected` | "<drive> isn't connected. Connect it and start <name> again." |
| `files-missing` | "<name>'s files are missing from <drive>. Remove <name> in VaporOS and add it again." |
| `installer-not-connected` | "<drive>, which holds <name>'s installer, isn't connected. Connect it and start <name> again." (`<drive>` the files place) |
| `installer-missing` | "<name>'s installer is missing from <drive>. Remove <name> in VaporOS and add it again." (`<drive>` the files place) |
| `no-space` | "<drive> is almost full. Free some space, then start <name> again." |
| `no-proton` | "<name> needs CachyOS Proton. Check Extensions in VaporOS, and <name>'s compatibility setting in Steam." |
| `choose-program` | "Choose what <name> starts in VaporOS, then start it again." |
| `program-missing` | "The program <name> starts is gone. Choose another one in VaporOS." |
| `cant-write` | "VaporOS couldn't write to <name>'s folder on <drive>. Check that it has space, then try again." |
| `setting-up` | "VaporOS is looking at what <name> installed. Start it again in a moment." |
| `damaged` | "<name>'s installer files are damaged. Check it in Apps in VaporOS." |
| `verifying` | "VaporOS is checking <name>'s files. Start it again in a moment." |
| `hook-failed` | "<name> couldn't start. Try again, or check it in Apps in VaporOS." (only with a key) |

**End of an install run.** While an app in phase `install` has a
`.vaporos/installing` newer than its `scanned_at`, vosd looks every 5 s
whether its tile runs: `gameproc.RunningApps` (see Units, *A Steam game
runs*) holds the shortcut's app id or game id (prepare's record, else
`crc32`). The first look, at least 10 s after the marker's time (the hook
touches it before it starts the tile's command, reaper included), that
finds it not running scans (*Scan*) and sets `installed_at` (and
`scanned_at`) to the time the scan began, so a run started during the scan
is watched too; until that scan records it, the tile's start is refused
with `setting-up`. A scan whose result cannot be saved (a full disk) is
tried again for that run only every 10 minutes; a program picked then moves the app to phase `play`, other
candidates move it to `play` with the card asking for a choice (a target
chosen before stays while it is still a candidate; after the run of an
installer among `added` it stays even where a program would be picked,
*Adding a setup*), and none
leaves it in `install` with `nothing-found`, so the tile's next start runs
the installer again. A scan that fails (`scan-failed`) moves it to `play`
too, where the card offers to look again. The watch survives a restart of vosd (it goes by the
files).

**Removal** (DELETE `/apps/{id}`; also an app's upload abandoned for 7 days,
while a setup being added that is abandoned only goes itself, *Adding a
setup*):
refused (409) while its tile runs (`running`) or a job or another change of
it runs (`busy`), except a check of its files (*Checking the files*), which
the removal stops (waiting up to 10 s for it to end, else `busy`). In one write of apps.json the app leaves `apps`, its key
joins `retired` and `leftovers` gains `{"disk","uuid","id"}`, and for a
split app `{"disk":<files_disk>,"uuid":<files_uuid>,"id"}` too (one entry
per drive and id); `steam.json` follows (a person's Steam restart). Then,
for each, on the system drive or on a game drive that is connected with
that `uuid` and whose root holds that drive's marker, the root is renamed
into its place's trash (gamerfs), the leftover entry goes, and `vos apps purge` deletes the
trash in the background as `vapor`, counting as busy `setting up an app`.
Saves inside the prefix go with it: the remove dialog says so and shows
`used`. A leftover whose drive is not connected stays until vosd sees that
drive with that UUID (at start and when storage changes), and one whose
root is gone just goes; one whose root on a game drive lacks the marker or
holds another drive's is dropped and its folder left as it is (logged). At start and when storage changes, vosd also purges
every `.trash-<id>-<n>` in the `apps/` folder of the system drive and of
each game drive `places` lists as `ok` (a purge cut short), and moves into the trash
every folder named like an id in the system drive's `apps/` folder that
neither `apps` nor `leftovers` names.
It never deletes a root on a game drive that apps.json does not name:
another VaporOS may keep its apps on that drive.

**Busy and jobs.** One lock guards the record, and each app has its own lock
for a change (409 `{"reason":"busy"}` while one runs). vosd runs `vos apps`
as `vapor` (`sysd.GamerCommand`, `sysd.AsGamer`'s `runuser` with stdout and
stderr read apart, so the unpack's progress lines arrive as it runs) with
the time limits above (purge within 30 minutes)
and takes only the codes it knows from a `{"refused"}` line. Any `vapor`
process can write into a job's pipes, so vosd keeps at most 1 MiB of a
job's stdout (past it the job is killed and fails) and logs at most 100 of
its stderr lines. Idle shutdown
counts as busy `receiving an app` (above) and `setting up an app` while an
unpack, scan, check of the files or purge runs. `apps.state` (the whole GET
`/apps` document) is published whenever it changes, at most every 250 ms,
and while uploads run their `received`, and while an unpack or a check runs
its progress, at most once a second.

**Going back.** A VaporOS without Apps (one built with extensions) writes a
`steam.json` without the apps' tiles and without `complete`, and `apps` is in
none of its `owners`, so its first prepare removes the tiles (their mappings
and records go too, the `deleted` marks stay), and its dispatcher refuses a
tile still in Steam as `not-mounted`. The files stay. Back on a VaporOS with
Apps the tiles come back under the same keys and app ids, without what the
person set on them in Steam (collections, art). An image built before
extensions keeps the tiles (*Going back* takes the dispatcher out of them),
which then start nothing. A later VaporOS's apps.json that this one cannot
read changes nothing (above): an apps.json with `added`, `adding` or `ready` is one
a VaporOS from before *Adding a setup* or *Ready-made setups* refuses (unknown fields), so there
no app is listed and the tiles stay as they are until a later version
runs again. vosd cannot tell whether the other slot has
Apps without reading it, so the control center's Go back dialog says, while
any app exists, that the apps leave Steam on a version from before Apps
until the next update, and that their files stay.

## HTTP API (`vosd`, port 80, prefix `/api/v1`, JSON)

**Middleware, in order:**
1. Source IP must be loopback, private, link-local or ULA (else 403, unless `web.allow_public`).
2. `Host` must be in the allowlist (`localhost`, `127.0.0.1`, `<hostname>`, `<hostname>.local`, `vaporos-setup.local`, any current local IP, with or without a port), else 421.
3. Security headers (CSP `default-src 'self'; img-src 'self' data:; frame-ancestors 'none'`, nosniff, same-origin referrer, `X-Frame-Options: DENY`).
4. Every request other than GET or HEAD must be same-origin, on every access level, else 403: with an `Origin` header, its scheme (http or https) and host:port must equal the request's own scheme and `Host` (default ports made explicit; the opaque `null` origin fails); without one, the request passes unless `Sec-Fetch-Site` is `cross-site`.
5. Session cookie `vos_session` (HttpOnly, SameSite=Strict, 30-day sliding).
6. For every non-GET on `Authed` routes, header `X-VOS-CSRF` must equal the session's csrf.
7. Activity: every `Authed` or `Setup` request and every event-stream connect counts as web-UI activity, which idle shutdown treats as busy (`web UI in use`) for 5 minutes. A request with `X-VOS-Passive: 1`, or the query `passive=1` (for `EventSource`, which cannot send headers), does not count; pages send it on refreshes nobody asked for. Signing in and setting the setup cookie always count.

**Access levels:**
- `Public`: no auth.
- `Authed`: valid session.
- `Setup`: installer or first-run setup code, via header `X-VOS-Setup: <code>` or a `vos_setup` cookie set by `GET /setup?code=…`. `?code=` counts only on a first-party navigation (`Sec-Fetch-Site` none, same-origin or absent, and `Sec-Fetch-Dest` document or absent); otherwise `/setup` redirects to the same URL without it. In installer mode the code is waived while no monitor is attached (no connected DRM connector other than writeback or a `video=<C>:e` one; none listed yet does not count), checked on every request.
- `Local`: loopback only.

**Errors:** `{"error":"message"}` with a proper status.

**Events:** `GET /api/v1/events` (Authed or Setup) is an SSE stream: `event: <topic>`, `data: <json>`. A new stream starts with the latest event of each topic except `system.message` and `pairing.pending`, which are live-only. `session.begin` and `session.end` replace each other, so only the newer of the two is replayed. Signed out and without a setup code, it answers 403 (`setup code required`), since it is Authed-or-Setup.

| Topic | Data |
| --- | --- |
| `update.progress` | `{phase,percent,bytes,total,version,error?}`. A stage goes through `check`, `download` (kernel, initrd and extension images), `write` (root into the idle slot), `verify` (read back), `install` (ESP) and `done`; `percent` covers the whole stage, with `download` and `write` sharing 0-80 % by their bytes (the files `download` fetches, and root's size for `write`), while `bytes` and `total` count the current phase, and in `write` only what it downloads (see "Block index"). Phase `error` carries why a stage stopped; `idle` ends a stage that found nothing to do (already up to date, or already staged); `cancelled` ends one that `POST /update/cancel` stopped |
| `update.state` | the update-state |
| `install.progress` | `{step,percent,message,state}` |
| `session.begin` | `{client,app?,mode,hdr,since,screen?}` (`app`: Sunshine's app, `Steam` or a game's name, omitted when Sunshine names none; `since`: when it was launched, RFC 3339 UTC; a resume keeps both). `screen`: the device's screen as `begin` resolved it, `{id,name,kind,kind_from,ui_scale,game_dpi}` (as GET `/display` `screens` has them; `id` is `""` when the device cannot be told apart, see Display policy, *Scaling*), with `ui_scale` and `game_dpi` what vosd aims for (`ui_scale` 0 for a screen on Steam's own automatic scale); omitted while `display.ui_scaling` is false. vosd never publishes `session.begin` again for a change of the screen, and a new event stream replays the first one: the current screen is GET `/status` `stream.screen`, whose `id` goes from `""` to the device's own when the scaler tells the client apart later (see Display policy, *Scaling*), and which is dropped or added when `display.ui_scaling` is turned off or on. What vosd applied, and later changes, come through `display.changed` and GET `/display` `screens`, joined by that `id` |
| `session.end` | `{}` |
| `pairing.pending` | `{name?}` |
| `pairing.state` | `{pairings:[{id,name,address}]}`: who waits for a PIN (as in GET `/sunshine` `pairings`), sent after vosd's first poll of Sunshine and whenever the list changes. An empty list ends any pairing prompt; Sunshine not answering counts as an empty list |
| `sunshine.state` | `{running}`: whether `vos-sunshine.service` is active (as in GET `/sunshine` `running`), sent after vosd's first poll of Sunshine and whenever it starts or stops |
| `display.changed` | `{}`: what GET `/display` answers changed: its settings or modes, a screen (stored by PUT or DELETE `/display/screens/{id}`, a size adopted from Steam, a scale or DPI applied) or `steam_ui` |
| `power.idle` | `{idle_seconds,shutdown_in,busy}` (as in GET `/power`; `busy` is null while idle; sent every 15 s while idle and whenever the busy reason changes) |
| `system.message` | `{level,text,welcome?}` (`level`: `info`, `warning` or `error`; `welcome` false: for the control center alone, the welcome screen does not show it) |
| `extensions.state` | the whole document (as in GET `/extensions`), sent whenever it changes, at most every 250 ms (see Extensions, Control center) |
| `apps.state` | the whole document (as in GET `/apps`), sent whenever it changes, at most every 250 ms, and an upload's `received` and a job's progress (an unpack, a check of the files) at most once a second (see Apps) |
| `steam.restarting` | `{until}` (RFC 3339): a person's Restart Steam during a session takes gamescope down on purpose until then at most (see Units, *Steam restart*) |
| `steam.restarted` | `{}`: that restart's attempt is over |

| Method + path | Access | Request → Response |
| --- | --- | --- |
| GET `/ping` | Public | `{"ok":true,"mode":"os\|installer","version"}` |
| GET `/auth/me` | Public | `{"authenticated":bool,"csrf":"…","needs_setup":bool,"installer":bool}` |
| POST `/auth/login` | Public | `{"password"}` → `{"csrf"}` + cookie; 401 on a wrong password; 409 while no admin password is set yet (as on the installer); 429 after 5 failures per IP (backoff up to 15 min), and (Retry-After 1) while another check from the same client is running; 503 when too many sign-ins (8) are being checked |
| POST `/auth/logout` | Authed | → `{}` |
| POST `/auth/setup` | Setup | `{"password"}` → `{"csrf"}`; only when auth.json is missing (first run after a CLI install); 409 in installer mode |
| POST `/auth/password` | Authed | `{"current","new"}` → `{}`; 403 on a wrong current password; shares the login limit (429, 503) |
| GET `/system` | Authed | `{"hostname","version","channel","booted_slot","uptime_s","cpu","gpu":{"vendor","name","driver","supported"},"ips":["…"],"mdns":"vapor.local","disk":{"data_total","data_free"},"temps":[{"name","c"}]}` |
| GET `/status` | Authed | installed system only (404 on the installer). One summary for page loads that never waits on Sunshine or ethtool: `{"system":…,"sunshine":…,"stream":{"client","app"?,"mode","hdr","since","screen"?}\|null,"display":…,"update":…,"power":…,"restart":{"needed":bool,"reasons":[{"kind":"update\|rollback\|display\|extensions","version"?}]}}`. `system`, `display` and `update`: as their GET routes. `sunshine`: GET `/sunshine` without `session`, from the 3 s poll (only `running` is asked now). `stream`: the session in progress as `session.begin` carries it (`screen` included, as it is now: with the `id` the scaler resolved later, and dropped or added when `display.ui_scaling` is turned off or on), null without one. `power`: GET `/power` without `wol`; keep-awake is checked now, the other busy reasons come from the last 15 s policy pass, and `profiles` is what power-profiles-daemon last answered. `restart.reasons`, in this order: `update` when `update.next_boot` is newer than the booted version, else `rollback` (both with `next_boot.version`), `display` while `display.reboot_needed`, and `extensions` while a restart would try the extensions' `pending` set (GET `/extensions` `restart.needed` while its `skip_once` is false); `needed` is true when there is one. Readers show a general 'restart to finish' for a kind they do not know. A part that fails is null and the others still answer |
| PUT `/system/hostname` | Authed | `{"hostname"}` → `{}`; the name (trimmed and lower-cased first) is one RFC 1123 label (1-63 of `a-z`, `0-9`, `-`, not starting or ending with `-`, no dots) and not `localhost`, else 400 |
| POST `/system/reboot`, `/system/poweroff` | Authed | → `{}`; acts a second later, after what Extensions, Steam, *Going back* does first |
| GET `/update` | Authed | update-state (with `held`) + `{"config":config.update,"booted_slot","other_slot":{"version","bootable","counting",…}\|null,"next_boot":{"slot","version"}\|null,"busy":bool,"progress":{…}\|null}` (`next_boot`: the entry systemd-boot starts next when it is not the running slot's: a staged update, or a rollback or downgrade waiting for a restart; null when a restart boots the running slot again or the ESP cannot be read) |
| POST `/update/check` | Authed | → `{"available":{…}\|null}` |
| POST `/update/stage` | Authed | `{"version"?}` → `{}` (progress via events); 409 while an update runs. Later refusals (on trial, rollback waiting for a restart, held, …) arrive as `update.progress` `{"phase":"error","error"}` |
| POST `/update/cancel` | Authed | → `{}`: stops the stage vosd runs (not a `vos update` from a shell). The outcome arrives as `update.progress`: `cancelled`, or `done` if it was already installing. 409 with the reason when nothing runs, when the running update is a `vos update` from a shell, or once the stage writes the ESP (phase `install`). A stage cancelled after writing began has already unhooked the idle slot (Write order 1), so no rollback target remains until the next stage. A cancel records no `last_error` and does not hold the version back: the next automatic check stages it again unless `auto` is `off` |
| POST `/update/activate` | Authed | → `{}` (reboots into the staged version, after what Extensions, Steam, *Going back* does first) |
| POST `/update/rollback` | Authed | → `{}` (next boot = other slot; UI then offers reboot); 409 with the reason |
| PUT `/update/settings` | Authed | `{"channel","auto"}` → `{}` |
| GET `/sunshine` | Authed | `{"running":bool,"version","streaming":bool,"session":{"client","mode","hdr","app"?,"since"}\|null,"pending_pairing":bool,"pairings":[{"id","name","address"}]}` (`session.client`: the device that started the running app; `session.app` and `session.since` as in `session.begin`; `since` falls back to when vosd saw the `session.begin`; `session` never carries `session.begin`'s `screen`) |
| POST `/sunshine/pair` | Authed | `{"pin","name","pairing_id"?,"kind"?}` → `{}` (Sunshine `POST /api/pin`); 409 when no device waits, or several wait and none is named. An empty `name` takes the name Sunshine has for the waiting device (`Moonlight` without one), except when that name is generic (empty, `roth`, `moonlight` or `unknown`, case aside) and the browser's source address is the waiting device's `address`, or their MACs are the same while one of the two addresses is IPv6 (two IPv4 addresses are two devices, even behind one MAC), and neither is an address the display manager saw several devices at (a router that NATs them, see Display policy, *Scaling*; there the browser may be another device than the one that pairs): the device is then named after the browser's User-Agent, `iPhone`, `iPad`, `Mac`, `Android phone`, `Android tablet` (also a Linux browser whose hint says tablet: Chrome on an Android tablet asking for desktop sites), `Steam Deck` (Steam's own browser only when its hint says handheld, or there is none), `Windows PC`, `Linux PC` or `TV` (else Sunshine's name stays), made unique among the paired devices (`iPhone 2`, `iPhone 3`, ...). `kind` (`phone\|handheld\|tablet\|laptop\|monitor\|tv`; empty or absent is no pick) is stored, once the pairing succeeds, as a hint with `you` for the waiting device's MAC, else its address (screens.json), so its first session already takes it as the user's pick and makes it its screen's own (see Display policy, *Scaling*); nothing is stored for an address several devices share; without a `kind`, when the PIN came from the device itself and it has no hint yet, its User-Agent alone gives it one when that says phone, tablet, handheld or TV. Another `kind` is 400 "kind must be phone, handheld, tablet, laptop, monitor or tv" |
| GET `/sunshine/clients` | Authed | `{"clients":[{"uuid","name","enabled":bool}]}` |
| DELETE `/sunshine/clients/{uuid}` | Authed | → `{}` |
| GET/PUT `/sunshine/settings` | Authed | `{"encoder","bitrate_kbps_max","audio_sink","gamepad"}`, a whitelisted subset (`audio_sink` `""` = Sunshine's default sink). Both answers add `"choices":{"encoder":["vulkan","vaapi","software"],"gamepad":["auto","xone","xseries","x360","ds4","ds5","switch","generic"],"bitrate_kbps_max":{"min":0,"max":1000000}}`: what the UI offers. PUT also accepts `nvenc`, ignores `choices` and answers the saved settings; 400 on any other value |
| GET `/sunshine/logs` | Authed | `text/plain`, last 2000 lines |
| POST `/sunshine/restart` | Authed | → `{}` |
| POST `/sunshine/end-stream` | Authed | → `{}`: closes the running Sunshine app (`POST /api/apps/close`), which ends every client's stream. Sunshine then runs the prep-cmd undo, so `session.end` follows. A Steam game the app started keeps running. 409 when nothing streams; 502/503 as the other Sunshine calls |
| GET `/display` | Authed | `{"profile":"amd\|none","virtual_connector","connectors":[{"name","status","physical":bool}],"available_connectors":["DP-2"],"modes":["WxH@R"],"current":"WxH@R"\|null,"hdr":bool,"learned":["WxH@R"],"added":["WxH@R"],"devices":[{"name","mode":"WxH@R","hdr":bool,"last_seen"}],"reboot_needed":bool,"state":"gaming\|welcome\|streaming\|none","planes":N,"ui_scaling":bool,"steam_ui":"ok\|idle\|starting\|resumed\|no-debugger\|unsupported\|off","screens":[{"id","name","kind":"phone\|handheld\|tablet\|laptop\|monitor\|tv\|unknown","kind_from":"you\|name\|browser\|resolution\|history\|stream\|default","guess","size","steam_auto":bool,"mode":"WxH@R","last_seen","ui_scale","game_dpi","savable":bool,"size_min"?,"size_max"?}]}` (`physical`: connected and not the virtual connector; `available_connectors`: disconnected DP/HDMI ports of a supported GPU other than the current one, what the UI offers as `virtual_connector`; `planes`: fb-backed planes on the virtual connector's CRTC, 1 while gamescope composites; `added`: valid `display.extra_modes` beyond the built-in list; `devices`: clients.json, newest first, a device once per mode it asked for (its first entry is its last mode); `learned` stays the union of `added` and the valid client modes beyond the built-in list; `ui_scaling`: `display.ui_scaling`; `steam_ui`: how sizing Steam stands, `ok` (vosd reaches Steam and holds its scale), `idle` (no session, or gamescope is down), `starting` (Steam is not ready yet), `resumed` (the stream was resumed without a `begin`: vosd holds nothing, and a change to the screen applies from its next start), `no-debugger` (nothing vosd trusts answers on Steam's debugger), `unsupported` (this Steam lacks the setters) or `off` (`display.ui_scaling` false); `screens`: screens.json's screens, most recently seen first, never null; while a session runs for a device that cannot be told apart, that session's screen comes first, with `id` `""` and `savable` false (nothing is saved for it, and the routes below cannot reach it); `kind`: the kind in effect (for the screen streaming now, the session's, a veto included), `kind_from` the signal it came from, `guess` the kind inference gives without the user's pick (one of `kind`'s words); `size`: the user's factor on VaporOS's own size (1.0); `steam_auto`: the screen uses Steam's own automatic scale; `mode`: the last mode it asked for; `ui_scale` and `game_dpi`: the Steam scale and `Xft.dpi` last applied, 0 before any (`ui_scale` is also 0 on Steam's own automatic scale); `size_min` and `size_max`, on the screen streaming now only: the sizes at and beyond which Steam's slider bounds hold its scale on the session's mode, within 0.4–2.5, so a size below `size_min` or above `size_max` changes nothing; see Display policy, *Scaling*) |
| POST `/display/modes` | Authed | `{"mode":"WxH@R"}` → `{"reboot_needed":bool}`: false when the running kernel took the new EDID live |
| DELETE `/display/modes/{mode}` | Authed | → `{"reboot_needed":bool}`: removes `WxH@R` from `display.extra_modes` and every clients.json entry that asked for it, then rewrites the learned EDID (live where it can, as POST, else after a reboot). A device that asks for the mode again teaches it again. 400 for a malformed mode; 404 when neither list holds it |
| PUT `/display/settings` | Authed | `{"hdr"?:bool,"virtual_connector"?,"ui_scaling"?:bool}` → `{}`; a new `virtual_connector` must be a DP/HDMI connector of the GPU. `ui_scaling` false hands Steam its automatic scale back and takes VaporOS's `Xft.dpi` away, true sizes the running session again (see Display policy, *Scaling*) |
| PUT `/display/screens/{id}` | Authed | `{"kind"?:"auto\|phone\|handheld\|tablet\|laptop\|monitor\|tv","size"?:number,"steam_auto"?:bool}` → the screen, as GET `/display` lists it. `kind` `auto` makes it automatic again, another kind is the user's pick (`kind_from` `you`); a new `kind` resets `size` to 1.0 unless the body has one; a `size` alone pins the kind in effect as the user's, unless that kind is the veto of the session streaming now (`kind_from` `stream` with a `kind` other than `guess`), which is never stored: then only the size is stored and the kind stays automatic; a `kind` or `size` without `steam_auto` turns `steam_auto` off. It answers once screens.json has it (also while `display.ui_scaling` is false), and while that screen streams the scaler applies it at once (see Display policy, *Scaling*). The body is checked before the id: 400 "kind must be auto, phone, handheld, tablet, laptop, monitor or tv", or "size must be between 0.4 and 2.5"; then 404 "no such screen" for an unknown id |
| DELETE `/display/screens/{id}` | Authed | → `{}`: forgets the screen (its kind, size, `steam_auto` and modes); the browser hints stay, so the device's next session is inferred anew. The screen of the session streaming now starts anew at once instead: it stays listed, automatic, at size 1.0, with only the session's mode, and the scaler applies that. 404 "no such screen" for an unknown id |
| POST `/display/hint` | Authed | `{"w":int,"h":int,"dpr":number,"touch":int}` → `{}`: what a browser says about its own screen (CSS `screen.width` and `screen.height`, `devicePixelRatio`, `navigator.maxTouchPoints`), stored as a hint (screens.json) under the MAC of the request's source address, else under that IPv4 address, with the kind its User-Agent gives (see Display policy, *Scaling*); from loopback, from an IPv6 address without a known MAC, or from an address several devices share, it stores nothing. Pages send it passive (`X-VOS-Passive: 1`). 400, checked in this order: "w and h must be between 1 and 20000", "dpr must be between 0.5 and 8", "touch must be between 0 and 20" |
| GET `/storage` | Authed | `{"disks":[{"path","parent"?,"type"?,"model","size","transport"?,"removable":bool,"uuid"?,"label"?,"fstype"?,"partlabel"?,"mounted_at"?,"is_system":bool,"steam_library":bool,"library_dir"?,"adopted":bool,"missing"?:bool,"free"?,"registered":bool,"registration_pending"?:bool}]}` (`library_dir`: `.` or `SteamLibrary`; `missing`: adopted but not attached; `registered`: adopted, and Steam's library list has a library on it; `registration_pending`: queued in steam-libraries.json) |
| POST `/storage/libraries` | Authed | `{"uuid"}` → `{"mountpoint","library","registered":bool,"registration_pending":bool,"hint"}` (config + mount now + add `library` to Steam's list now, or once Steam is not running). Only ext2/3/4, btrfs, xfs, f2fs and NTFS (ntfs3), never exFAT/FAT (`storage.LibraryFS`, shared with the installer and generator); else 400. A disk with no library gets a new vapor-owned `SteamLibrary/` |
| DELETE `/storage/libraries/{uuid}` | Authed | → `{}` |
| GET/PUT `/power` | Authed | `{"idle_shutdown","idle_minutes","profile","profiles":["power-saver","balanced","performance"],"keep_awake_until"?,"wol":[{"iface","mac","enabled","supported","ipv4"?,"prefix"?,"broadcast"?}],"busy":{"reason","web"?}\|null,"web_until"?,"idle_seconds","shutdown_in"}`. PUT takes `idle_shutdown`, `idle_minutes` (1–1440) and/or `profile` and answers the same document. `profiles`: the power plans this PC offers, of `power-saver`, `balanced` and `performance` in that order (see Units, *Power plan*); empty when power-profiles-daemon did not answer the last time vosd asked, which GET does every time. `profile`: the plan in use, config.json's `power.profile`, or `balanced` when that is no plan or `profiles` has plans but not that one. PUT with `profile` switches the plan before it saves anything: 400 `profile must be power-saver, balanced or performance`; 502 `power-profiles-daemon is not answering`, or `power-profiles-daemon did not switch to the <profile> power plan`; 409 `this PC does not offer the <profile> power plan`; none of them saves `idle_shutdown` or `idle_minutes` either. `wol`: every wired NIC; `enabled`: magic-packet wake is armed; `supported`: the NIC can wake on a magic packet; `ipv4`, `prefix`, `broadcast`: its first IPv4 address that is neither loopback nor link-local, the prefix length and the subnet's broadcast address (all omitted without one; `broadcast` is also omitted on a /31 or /32). `busy`: why the machine stays awake, null when idle. `busy.web`: web-UI activity is the only reason. `web_until`: when web-UI activity stops keeping it awake (UTC, whole seconds), present whenever that activity counts, whatever the reason, and omitted otherwise. `idle_seconds` and `shutdown_in`: the idle timer in seconds (`0` and null while busy; `shutdown_in` is also null with idle shutdown off) |
| POST `/power/keep-awake` | Authed | `{"minutes"}` (0 = clear) → `{}` |
| GET/PUT `/ssh` | Authed | `{"enabled","keys":[…]}` |
| GET `/extensions` | Authed | installed system only. `{"extensions":[{"id","name","summary","category":"runtime\|system\|app","core":bool,"upstream":{"name","url","license"},"caveats":["…"],"state":"installed\|not-installed\|installing\|restart-needed\|needs-attention\|not-in-this-version","wanted":bool,"mounted":bool,"size","progress":null\|{"bytes","total"},"reason","permissions":["…"],"runs_as_root":bool,"downloads":[{"what","from","checked":"pinned\|publisher-hash\|none","runs_code":bool,"when":"install\|update\|launch"}],"settings":[{"key","type":"bool\|choice\|disk","label","help","restart":bool,"choices":["…"],"value","needs_password":bool,"required":bool}],"actions":[{"name","label","confirm":{"title","body","button","tone"}\|null}],"web":{"port","label"}\|null,"web_running":bool,"status":[{"text","tone"?}],"copy":{"install","remove"},"requires":["…"],"required_by":["…"],"needs_password":bool,"module_options":bool,"steam":{"compat_tool","forces":[{"app","name"}],"hooks":[{"app","name"}],"shortcuts":[{"name"}]}\|null}],"restart":{"needed":bool,"auto":bool,"reason"},"skip_once":bool}` (every list is a list, never null; `value` is a bool, or a string for `choice` and `disk`; the states, `reason`, `steam`, `restart` and `skip_once`: see Extensions, Control center) |
| POST `/extensions/{id}` | Authed | `{"options"?:{"<setting>":value},"password"?}` → the GET `/extensions` document: adds the extension and what it requires. 400 for a bad body or options, or no drive for a `required` disk setting of what it adds; 403 for a missing or wrong password when it needs one (`needs_password`, or an option whose setting `needs_password`), 429 and 503 as POST `/auth/password`; 404 for an unknown id; 409 with the reason when this version lacks it, it is core, it conflicts with a wanted or core extension, its images do not fit, or a descriptor it checks cannot be read |
| DELETE `/extensions/{id}` | Authed | query `purge=0\|1` (else 400) → the GET `/extensions` document: stops its units, undoes what its helper set up (`purge`: and deletes its data, moved aside first and deleted in the background; its system data and settings stay when its helper failed) and removes it at the next restart. 404 for an unknown id; 409 for core, while a wanted extension requires it, or when its descriptor cannot be read |
| PUT `/extensions/{id}/settings` | Authed | `{"settings":{"<setting>":value},"password"?}` → the GET `/extensions` document. 400 for an unknown setting or a value it does not take; 403, 429, 503 for the password a changed setting that `needs_password` needs; 404 for an unknown id; 409 when its descriptor cannot be read |
| POST `/extensions/{id}/actions/{name}` | Authed | `{"args"?:{…}}` → the GET `/extensions` document, once the action ran. 400 when `args` is not an object or is larger than 64 KiB; 404 for an unknown id or action; 409 while the extension is not running (mounted); 500 when the action failed ("<label> didn't finish. Try again.", or "… in time …") |
| POST `/extensions/{id}/retry` | Authed | → the GET `/extensions` document ("Try again": forgets the failed set, sets the extension up again). 404 for an unknown id |
| POST `/extensions/skip-once` | Authed | → `{}`: the next boot mounts no extension (a change waiting for a restart then applies at the restart after it, see `restart`) |
| DELETE `/extensions/skip-once` | Authed | → `{}`: the next boot mounts the extensions again (takes POST's flag back) |
| GET `/apps` | Authed | installed system only (404 on the installer, as every `/apps` route). `{"apps":[{"id","key","name","kind":"windows","source":"installer\|installer-archive\|exe\|archive\|folder","disk","drive":{"label","connected":bool},"files_disk","files_drive":{"label","connected":bool},"state":"receiving\|unpacking\|ready\|failed","phase":"install\|play","error","files":[{"path","size","received"}],"bytes","received","installer","installers":["…"],"checked":"\|ok\|damaged\|unchecked","damaged":["…"],"target","workdir","args":["…"],"candidates":[{"target","workdir","args","label","from":"start-menu\|desktop\|files\|program-files\|drive-c\|typed"}],"used","steam":{"status":"pending\|added\|deleted\|off","gameid"?},"running":bool,"job":null\|{"kind":"unpack\|scan\|verify\|fetch","bytes"?,"total"?},"adding":null\|{"folder","files":[{"path","size","received"}],"bytes","received","installer","ready","error":"\|fetch-failed\|mismatch\|no-space"},"ready":[{"installer","id"}]}],"proton":bool,"streaming":bool,"limits":{"chunk":16777216,"files":4096,"receiving":2},"places":[{"disk","label","free","ok":bool,"reason"?:"drive-not-connected\|wrong-filesystem\|unknown-drive"}],"ready":[{"id","name","about","file","size"}],"local":bool}` (every list a list, never null; apps in `created` order; `drive.label` and a place's `label` are `""` for the system drive; `connected`: the place's judgement (see Apps, *Places*); `files_disk` and `files_drive`: the files place, the same as `disk` and `drive` unless split; `bytes` and `received`: of all its files; `used`: the record's `used` plus `files_used`; `steam`: see Apps, *Steam*, `gameid` as a decimal string; `running`: its tile runs (`gameproc.RunningApps`), looked at when the document is made; `checked` and `damaged`: the last check of an installing app's files (see Apps, *Checking the files*); `job`: an unpack, a check of the files or a ready-made setup's download (with its progress) or a scan running; an app's `ready`: which of its `installers` are ready-made setups, by id, in path order (the record's `ready`); `adding`: the setup being added (see Apps, *Adding a setup*), `folder` its `added-<n>`, the paths and `installer` as the record has them, beneath that folder, `bytes` and `received` of its files, `ready` the id of the ready-made setup VaporOS downloads (`""` for an upload) and `error` why its download failed (`""` while it has not; see Apps, *Ready-made setups*), while the app's own `files`, `bytes` and `received` never count a setup added later; `ready`: the list of ready-made setups, in its order, `file` the installer's name and `size` its bytes; `proton`: Steam's default compatibility tool is installed (vosd's `steam.json` names one); `streaming`: a session runs; `places`: the system drive, then each adopted game drive, `free` the bytes beyond the reserve, rounded down to 256 MiB so the document does not follow every write; `local`: this request comes from the local network (`api.LocalSource`), where apps may be added, GET's alone: `apps.state` leaves it out). 503 while apps.json cannot be read |
| POST `/apps` | Authed | `{"name","source","disk","files_disk"?,"files":[{"path","size"}],"installer"?}` → 201 the app, as GET lists it (see Apps, *Adding*). 400 for a name, source, path, size, installer or disk that breaks the rules (a multi-part archive, no installer among the files, a `files_disk` other than `disk` for a portable source); 403 from a source that is not loopback, private, link-local or ULA (also while `web.allow_public` is on; `api.LocalSource`); 409 `{"reason":"too-many\|no-proton"}` (`too-many`: 2 uploads run, apps receiving and setups being added alike) or `{"reason":"drive","disk"}`; 507 `{"code":"no-space","need","free","disk"}` |
| PUT `/apps/{id}/files/{n}` | Authed | query `offset=N`; `application/octet-stream`, at most 16 MiB → `{"received"}` (see Apps, *Uploads*). 400 for bytes past the file's size; 403 as POST `/apps`; 404 for an unknown app or `n`; 409 `{"received"}` when `offset` is not what was received, `{"reason":"drive-not-connected\|files-missing\|busy"}` (see Apps, *Uploads*); 410 for an app that was removed (`retired` holds `apps/<id>`); 408 when its body took more than 2 minutes; 413, 415; 507 `{"code":"no-space"}` |
| POST `/apps/{id}/setup` | Authed | `{"files":[{"path","size"}],"installer"?}`, or `{"ready":"<id>"}` for a ready-made setup VaporOS downloads (see Apps, *Ready-made setups*) → 201 the app, with `adding` (see Apps, *Adding a setup*). 400 for a portable app, files or an installer that break the rules, `ready` with files or an installer, or an id the list does not have; 403 as POST `/apps`; 404; 409 `{"reason":"not-ready\|adding\|busy\|drive-not-connected\|files-missing\|too-many"}`; 507 `{"code":"no-space","need","free","disk"}` |
| PUT `/apps/{id}/setup/files/{n}` | Authed | as PUT `/apps/{id}/files/{n}`, for file `n` of `adding.files`. 409 `{"reason":"no-setup"}` when no setup is being added, or a ready-made one is |
| POST `/apps/{id}/setup/fetch` | Authed | → the app: downloads the ready-made setup being added again, from what the box has of it (see Apps, *Ready-made setups*). 404; 409 `{"reason":"no-setup\|busy"}` |
| POST `/apps/{id}/setup/finish` | Authed | → the app: the setup's files join it, its installer runs at the tile's next start (phase `install`); an app with no setup being added, or with a ready-made one, is answered as it is. 404; 409 `{"reason":"incomplete\|busy\|drive-not-connected\|files-missing"}` |
| DELETE `/apps/{id}/setup` | Authed | → the app, without `adding`: cancels the setup being added (a download that runs is stopped first) and deletes what it received. 404; 409 `{"reason":"no-setup\|busy"}` |
| POST `/apps/{id}/finish` | Authed | → the app: unpacks an archive, scans a portable app, makes an installer ready (see Apps, *Uploads*); an app no longer `receiving` is answered as it is. 404; 409 `{"reason":"incomplete\|busy\|drive-not-connected\|files-missing"}` |
| PUT `/apps/{id}` | Authed | `{"name"?,"target"?,"workdir"?,"args"?,"phase"?,"installer"?}` → the app. `target`: a candidate's of the last scan, or one `vos apps scan --check` passes (a `target` without `workdir` takes the candidate's, or its folder); `phase` `install` only for a source that installs; `installer`: one of `installers`, for a source that installs (400 otherwise), changing nothing else, alone or with `phase`. Only a new `name` changes `steam.json`. 400 for a value that breaks the rules of Apps, *Record*, or a target that is no program; 404; 409 `{"reason":"busy\|not-ready"}` (`target`, `workdir`, `args`, `phase` or `installer` for an app that is not `ready`, so a failed app keeps its `error`) |
| POST `/apps/{id}/scan` | Authed | → the app, once the scan ran (see Apps, *Scan*). 404; 409 `{"reason":"not-ready\|running\|busy"}` (not `ready`; its tile runs; a job or change runs) |
| POST `/apps/{id}/verify` | Authed | → the app, its check of the files started ("Check files again", see Apps, *Checking the files*): `checked` `""`, `damaged` `[]`, `job` `{"kind":"verify"}`, or `checked` `"unchecked"` at once, with no job, for an `installer` app whose files hold no `.md5` file. 400 `{"error":"<name> has no installer to check"}` for a portable app; 404; 409 `{"reason":"not-ready\|running\|busy\|drive-not-connected\|files-missing"}` (not `ready`; its tile runs; a job or change runs; the files place's judgement) |
| POST `/apps/{id}/start` | Authed | → `{"started":true}`: while a session runs and `steam.status` is `added`, runs `vos session launch steam://rungameid/<gameid>` as `vapor` in the background (which waits for Steam, see Binary), answering at once. 404; 409 `{"reason":"not-streaming\|not-in-steam-yet\|game-running"}` (no session; `steam.status` other than `added`; a Steam game runs) |
| POST `/apps/{id}/readd` | Authed | → the app, with a new key ("Add to Steam again", see Apps, *Record*); a person's Steam restart follows. 404; 409 `{"reason":"not-deleted\|busy"}` unless `steam.status` is `deleted` |
| DELETE `/apps/{id}` | Authed | → `{}`: removes the app and deletes its folder, saves included (see Apps, *Removal*), stopping a check of its files that runs. 404; 409 `{"reason":"running\|busy"}` |
| POST `/apps/restart-steam` | Authed | → `{"restarting":bool}`: a person's Steam restart *now* (see Units, *Steam restart*), also during a session; `restarting` false when Steam is not running (its next start applies what changed). 409 `{"reason":"game-running"}` while a Steam game, an app's included, runs |
| GET `/install/probe` | Setup | query `?source=&channel=` (optional); returns `"source","channel","version","min_size","source_error"` plus `{"disks":[{"path","model","size","transport","removable","is_live","has_vaporos","hostname"?,"steam_libraries":[{"uuid","label","path"}]}],"ips":[…],"timezone":"Europe/Brussels","gpu":{…}}`; `hostname` is the name the VaporOS install on that disk answers to (`<hostname>.local`, the one a repair keeps), read from `etc/upper/hostname` on its vos_data (mounted read-only without journal replay, never while an install runs); omitted when unknown |
| POST `/install` | Setup | `{"disk","mode":"erase\|repair","hostname","password","timezone","libraries":["uuid"],"source":"","channel":""}` → 202 `{"job":"id"}`; empty source means the live medium; `oci://` sources take `channel` (default: the live image's channel, then `main`); in repair, an empty hostname or timezone keeps the installed one; `hostname` (lower-cased first) follows PUT `/system/hostname`'s rule, so `localhost` is a 400 |
| GET `/install/status` | Setup | `{"state":"idle\|running\|done\|failed","step","percent","message","error"}`; `step` is one of `probe`, `partition`, `write`, `verify`, `bootloader`, `configure`, `done` (empty while `idle`) |
| POST `/install/reboot` | Setup | → `{}` |
| GET `/welcome` | Local | the welcome.json content without the setup code (`code` empty, `qr` cut before `setup?`) |

**Pages** (server-rendered shells plus JS modules that call the API): `/` home, `/devices`, `/screen`, `/system` with `/system/updates`, `/system/power`, `/system/storage`, `/system/extensions`, `/system/apps`, `/system/settings`, `/system/logs` and `/system/about`, plus `/login` and `/setup` (the first-run password, or the installer wizard on the ISO). The old paths `/pair`, `/streaming`, `/display`, `/storage`, `/updates`, `/power` and `/advanced` answer 303 to their new pages (`/pair` goes to `/devices#pair`) and keep the query. On the ISO, every page answers 303 to `/setup`. There are no external assets (no CDN): everything is embedded. The installer's `/setup` adds `connect-src 'self' http://*.local`. `/login`'s `?next=` returns to a path on vosd's own origin, or to an extension's web UI: an `http` URL with the sign-in page's own host name, no user info and another explicit port of 1024 or more.

**Extension web UIs** (installed systems only; a second listener per port, `internal/extensions`): for each `network.ports` entry with mode `proxied` (never one whose port or upstream port is reserved, 47990 or 31911, see Firewall) of an extension this boot mounted that `wanted` ∪ core (with their requirements) still wants, vosd listens on `:<port>` (every address) while each of its `services` that is not a template is active. It looks every 5 s and whenever the ports file is written; a unit that is activating or reloading keeps a port already served, and a port that cannot be bound is logged and tried again, never stopping vosd. Each request passes, in order:
1. the source IP is loopback, private, link-local or ULA, whatever `web.allow_public` says (else 403);
2. `Host` is in vosd's allowlist (else 421);
3. a request other than GET or HEAD is same-origin, as on vosd (else 403);
4. it carries a live `vos_session` (else GET and HEAD answer 303 to `http://<host>[:<vosd's port>]/login?next=<URL-escaped http://<host>:<port><request URI>>`, the port the one it came in on, and the rest 401).

None of vosd's headers are added (no CSP). Only a request other than GET or HEAD, or a navigation (`Sec-Fetch-Mode: navigate`, or, without that header, which browsers send only to secure origins, an `Accept` with `text/html`), counts as web UI activity. The request then goes to the entry's `upstream` on loopback (`httputil.ReverseProxy`: `Rewrite` with `SetXForwarded`, so `X-Forwarded-For` is the peer and a client's own forwarding headers are dropped; `Host` as the browser sent it; flushed as it comes, for event streams) without `vos_*` cookies or `X-VOS-*` headers, and the answer loses any `Set-Cookie` of a `vos_*` name (cookies are per host, not per port). An upstream that does not answer is 502 "`<name>` isn't answering. Try again in a moment.". The firewall opens the port to the local network only (see Firewall).

## Session protocol (`/run/vos/session.sock`)

Served by the display manager (`display.Manager.Run`), not by the daemon.

Newline-delimited JSON, one request and one response per connection.
- `{"op":"begin","client":"<SUNSHINE_CLIENT_NAME?>","app":"<SUNSHINE_APP_NAME>","width":W,"height":H,"fps":F,"hdr":bool,"audio":"2.0|5.1|7.1"}` → `{"ok":bool,"mode":"WxH@R","hdr":bool,"message":"…"}`
- `{"op":"end"}` → `{"ok":true}`

`vos session begin` reads `SUNSHINE_CLIENT_NAME`,
`SUNSHINE_CLIENT_WIDTH/HEIGHT/FPS/HDR`, `SUNSHINE_CLIENT_AUDIO_CONFIGURATION`
(`audio`, omitted unless it is `2.0`, `5.1` or `7.1`) and `SUNSHINE_APP_NAME`
from the environment. vosd gives a request 80 s and answers on its own if the handler overruns. It **always exits 0**, with a
hard timeout of 90 s.

vosd ends a session itself (as `end` would) when Sunshine's serverinfo has
reported `SUNSHINE_SERVER_FREE` for 30 s while no `begin` or `end` is running,
so a Sunshine that crashed mid-stream does not hold gamescope or keep the PC awake.

For idle shutdown a stream counts only while someone is at it: vosd reads
every `/dev/input/event*` device (Sunshine's virtual keyboard, mouse and
controllers, and anything plugged in; not a controller's motion sensors,
`INPUT_PROP_ACCELEROMETER`), and a stream is a busy reason for 1 minute after
the last input, after it started and after a client left or came back. A
client left connected to Steam's home screen thus lets the idle timer run,
and the PC powers off under it. A game that runs, a download and the other
busy reasons do not depend on input.

## Welcome screen (`/run/vos/welcome.json`, written by vosd, mode 0600)

```json
{"mode":"os|installer","hostname":"vapor","url":"http://vapor.local","ip_url":"http://192.168.1.50",
 "qr":"http://192.168.1.50/","code":"ABCD-EFGH","title":"VaporOS","status":"Ready to stream",
 "detail":"Open this address on your phone or computer","version":"…",
 "tone":"ready","attention":"pair","progress":42}
```
`qr` is `<base>/setup?code=<code>` while a setup code exists, else `<base>/pair` while a Moonlight device waits for its PIN, else `<base>/`; `<base>` is `ip_url`, or `url` when there is no address yet.

`tone` is the state word of `design/tokens.json` that the screen is coloured by: `ready`, `streaming`, `updating`, `restart-needed`, `asleep`, `fault` or `installing`; empty (omitted) is neutral, and a reader treats an unknown word as neutral. vosd sets it in the same place as `status`: `installing` for the installer, the setup code, a running or finished install; `fault` for no supported GPU, no network and a failed install; `restart-needed` while the virtual display waits for a restart; `streaming` during a session; `updating` while an update downloads or writes; `ready` otherwise, a staged update included. With no network, `tone` stays neutral for the first 15 s after vosd starts. `tone` is `asleep`, and `status` says so, while an idle shutdown is at most 2 minutes away (`power.idle` `shutdown_in` ≤ 120). `attention` is `pair` while a device waits for its PIN (the tone is unchanged). `progress` is the percent (0–100) of a running install or update, 100 once an install is done; omitted when 0. `status` and `detail` stay the words; `tone`, `attention` and `progress` only decide how the screen looks.

The virtual EDID's PNP id is `VOS` (not assigned in hwdata's pnp.ids, so gamescope falls back to the raw id) and its monitor name `VaporOS`, so gamescope's `modes.cfg` key is `VOS VaporOS`; vosd still reads the real key from `gamescopectl` at runtime instead of assuming it. vosd keeps gamescope compositing (the `composite_force` convar and the `GAMESCOPE_COMPOSITE_FORCE` root property, which Steam can reset) and re-asserts it every 5 s during sessions, because stock Sunshine's KMS capture loses the picture when gamescope scans a game out on its own plane.

`vos welcome` redraws whenever the file changes (poll 1 s). It lights every
connected physical connector with its preferred mode. It also lights the
virtual connector (if configured) with a 1920x1080 splash, because Sunshine
probes the encoder on the virtual connector before prep-cmd runs. While
running it keeps the VT keyboard off (`K_OFF`, echo off, input flushed) and VT
switching locked. On exit it flushes input, restores the previous keyboard
mode and unlocks switching, but leaves tty1 in `KD_GRAPHICS`. It never reads
input and exits cleanly on SIGTERM (releasing DRM master).

## Serial lines (harness contract; written to `/dev/ttyS0` if present)

- `VOS-READY mode=installer version=<v> ip=<ip> code=<code|->`: the installer API is up (`-` while the code is waived).
- `VOS-READY mode=os version=<v> ip=<ip> code=<code|->`: the installed system is up (the code appears only when auth.json is missing).
- `VOS-INSTALL state=<done|failed> message=<…>`
- `VOS-HEALTH result=<ok|degraded|failed> failures=<a; b|->`: written by `vos health` on every installed boot.
- `VaporOS: extensions mode=<mode> set=<n|-> mounted=<id,...|-> skipped=<id:reason,...|-> reason=<reason,...|->`: written by the initramfs on every installed boot, with `/run/vos/extensions.json`'s words (its space-separated reasons joined with commas, so every field is one word).

vosd re-emits `VOS-READY` whenever its IP changes.

## Units

**System**, in `/usr/lib/systemd/system`:
- `vosd.service`: `ExecStart=/usr/bin/vos daemon`, `Restart=always`
- `vos-welcome.service`: started and stopped by vosd only
- `vos-health.service`: `FailureAction=reboot` (see "Health")
- `vos-generator` (`/usr/lib/systemd/system-generators`), following `/run/vos/extensions.json` and never intent: for each mounted extension, the system units its shipped descriptor (`/usr/share/vos/extensions/<id>.json`) lists in `services` with scope `system` are wanted by `multi-user.target` (`.service`), `sockets.target`, `timers.target` or `paths.target` by suffix (an instance links to its template's file); a unit file that is missing is logged and skipped. On a trial boot (mode `pending`, or any boot systemd-boot counts: `LoaderBootCountPath-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f` in efivars, the variable `vos health` reads, also when `vos.ext=0` or `skip-once` left mode `off` or the report cannot be read) it writes `vos-health.service.d/50-vos-trial.conf`: `[Unit]` `JobTimeoutSec=10min`, `JobTimeoutAction=reboot-force`. It always exits 0
- `seatd.service.d/vos.conf`
- `power-profiles-daemon.service` (enabled) holds the power plan. *Power plan:* vosd asks it over the system bus with `busctl` (name and interface `org.freedesktop.UPower.PowerProfiles`, object `/org/freedesktop/UPower/PowerProfiles`; a call starts the daemon when it is not up yet), each call within 5 s. It reads the property `Profiles` for the plans the PC offers (a PC without a processor or platform driver the daemon knows, a VM for one, offers `power-saver` and `balanced` only) and sets `ActiveProfile`: at start, and again on each of the next 15 s policy passes until the daemon answers (8 tries in all), to config.json's `power.profile`, or to `balanced` when the PC does not offer that one; and on PUT `/power` with `profile`. The image has no `powerprofilesctl` that runs (it needs python-gobject)
- `vos-firewall.service`: `/usr/lib/vos/vos-firewall`, which loads `/usr/lib/vos/nftables.nft` with the optional rules of config.json and `/var/lib/vos/ext/ports` in one transaction (see Firewall); vosd reloads it when either changes
- every `systemd-sysext*` and `systemd-confext*` unit is masked: only the initramfs merges extensions
- no `RuntimeWatchdogSec` in `/usr/lib/systemd/system.conf.d`: CachyOS blacklists the hardware watchdog drivers, and only trial boots load them and set it, in `/run/systemd/system.conf.d/50-vos-trial.conf` (see Extensions, Trial and promotion)

No keypress, local or from a Moonlight client, reboots or suspends the box: `ctrl-alt-del.target` is masked, `system.conf.d/vos.conf` sets `CtrlAltDelBurstAction=none`, `sysctl.d/99-vos.conf` sets `kernel.sysrq = 0`, and logind ignores the reboot, suspend and hibernate keys (and their long presses). Nor does Steam: logind refuses `vapor`'s Suspend (no polkit rule grants it), and vosd keeps Steam's idle sleep off and wakes an interface Steam left in its suspend screen (see Display policy, *Steam's sleep*).

**User** (`vapor`), in `/usr/lib/systemd/user`, controlled by vosd via `systemctl --user -M vapor@`:
- `vos-gamescope.service`: env from `%t/vos/gamescope.env` (`VOS_OUTPUT`, `VOS_GS_EXTRA`); `GAMESCOPE_MODE_SAVE_FILE=%h/.config/gamescope/modes.cfg`; `ExecStartPre=-/usr/bin/vos steam prepare` first, so every start of Steam follows the mounted extensions, and `ExecStopPost=-/usr/bin/vos steam prepare`, so every stop (at shutdown too) applies the latest `steam.json` while Steam is down (see Extensions, Steam). vosd stops it itself right before a restart or power off of its own whose next start goes back to a VaporOS built before extensions, then runs `vos steam prepare --unwrap` (see Extensions, Steam, *Going back*). gamescope runs with `--xwayland-count 2` (Steam on the first X display, games on the second, which gamescope names in Steam's environment as `STEAM_GAME_DISPLAY_0`) and starts `steam -gamepadui -steamos3 -cef-enable-debugging -devtools-port 31911`: Steam's CEF remote debugging, which Steam binds on 127.0.0.1 only, which only root can reach (see Firewall) and which vosd uses for nothing but Steam's display scale and Steam's sleep (see Display policy, *Scaling* and *Steam's sleep*). The flags are static (also while `display.ui_scaling` is false), 31911 lies below the ephemeral port range, and there is no other debugging port (no 8080, no fallback)
- `vos-sunshine.service`: `/usr/bin/sunshine %h/.config/sunshine/sunshine.conf`; ordered `After=` gamescope with no dependency on it; no `[Install]`. vosd starts it on every boot and again whenever it is inactive (checked every 10 s), only with a supported GPU. After each start or restart vosd reads that run's log until Sunshine's web UI is up: a run that logged `Platform failed to initialize` (its KMS capture found no lit plane, e.g. it came up before gamescope's first modeset) never recovers by itself and fails every stream with error 503, so vosd restarts it while idle, 5 s after the failure and then backing off to 2 min; each such restart waits, for at most 30 s, until gamescope drives the virtual connector on exactly one lit plane (below), so the new run maps the right monitor index. Sunshine also maps `output_name` to a KMS monitor index (the n-th lit plane across `/dev/dri/card*`, cursor planes left out) once per run and checks capture against it before a stream's prep command runs, so a run that started while gamescope scanned out on two planes (at boot, before vosd forces composition) keeps an index that names no plane once gamescope composites into one, and fails every stream with error 503 (`Couldn't find monitor [N]`). While idle, on every 3 s poll for the first 2 min after a run's web UI came up and then at most every 15 s, vosd compares the index in the run's last `Mapped '<output>' to kmsgrab monitor index N` line with the one a fresh run would pick now, which it only works out while gamescope drives the virtual connector on exactly one lit plane and no other card lights a plane; when they differ on two checks in a row it restarts Sunshine, and restarts for this back off from 1 min to 30 min while the mismatch lasts.

Both user units carry `ConditionKernelCommandLine=!vos.mode=live`.

vosd starts, stops and restarts user units through `-M vapor@`, which opens a PAM `login` session for `vapor` per call and so also brings its manager up when it is not running yet. It reads their state (`is-active`, `show`, `list-units`) without a session, since its polls (Sunshine's every 3 s, the display's every 15 s) would otherwise log a session close in `vapor`'s journal each time and rotate the boot's logs away: it runs `systemctl --user` as `vapor` (uid and gid 1000, no supplementary groups, no PAM) with `XDG_RUNTIME_DIR=/run/user/1000`, so systemctl reaches the manager's private socket `/run/user/1000/systemd/private`; by hand, `setpriv --reuid=vapor --regid=vapor --clear-groups env XDG_RUNTIME_DIR=/run/user/1000 systemctl --user is-active vos-sunshine.service`. While that manager is not up, `is-active` prints nothing and the units count as not running.

**Display policy (vosd):**
- **No GPU profile:** no gamescope. Show the welcome screen if any connector is connected.
- **GPU and no physical monitor:** gamescope and Steam run permanently, and Sunshine runs.
- **GPU and a monitor:** the welcome screen runs while idle. `session begin` stops it, starts gamescope and applies the mode. `session end` plus 60 s idle (no game or download) stops gamescope and starts the welcome screen again.
- **HDR:** every `begin` sets gamescope's HDR to the session's (the client's HDR, when `display.hdr` allows it and the GPU profile does HDR on the virtual connector) live, with no restart and under a running game too, before the mode switch when gamescope runs (so the mode's settling covers it) and once a fresh one answers otherwise: the `hdr_enabled` convar and the `GAMESCOPE_DISPLAY_HDR_ENABLED` root property, which is where Steam's own per-display "Enable HDR" setting goes, whatever gamescope was started with. `VOS_GS_EXTRA` carries `--hdr-enabled` with the last session's HDR, for gamescope's next start. While the session lasts vosd sets both again every 5 s when the property is unset or differs (Steam writes its setting at its start and on display changes).
- **Scaling** (`display.ui_scaling`, default true; the scaler in `internal/display`, Steam's side in `internal/display/steamui`): the virtual display keeps each client's own mode, and vosd sizes Steam's interface (gamepadui, its overlay, Quick Access and menus) and the DPI games read from the X server for the screen of the device that streams. Under gamescope every client shares one Steam display identity (one EDID, which claims a large display), whose automatic scale is about `sqrt(W·H / 1,266,000)`, a virtual 1500x844 on a 16:9 mode (Valve's TV density), so vosd sets Steam's scale at every `begin` and never leaves it as the last device left it.
  - *Screens.* As its very first step, `begin` reads the TCP connections of `/proc/net/tcp` and `/proc/net/tcp6` in state ESTABLISHED (`01`) on Sunshine's HTTPS port 47984 (Moonlight's `/launch` is in flight) by remote address (not port; loopback ignored, IPv4-mapped IPv6 unmapped), and again just before it replies: when exactly one address is in both, that is the client. Otherwise the client is ambiguous, and during the session's first 60 s the scaler looks at the connections on Sunshine's RTSP port 48010 (any state, TIME_WAIT included), which the client makes right after `/launch`: it counts only those that were not there when `begin` handed over (by remote address and port: another device's leftovers from its own stream, or a connection held open, stay out; a device's new connections have new ports), from addresses that were in all of `begin`'s samples, and, if that names exactly one, applies once more (GET `/status` `stream.screen` and GET `/display` `screens` then carry that screen's own `id`); never after a resume. The client's MAC comes from the kernel's neighbour table (netlink `RTM_GETNEIGH`, both families; reachable, stale, delay or permanent entries with a non-zero address). A screen's key is the client's name when it is not generic (empty, `roth`, `moonlight` or `unknown`, case aside), else `<name>@<mac>`, else `<name>@<ip>`, else none; its `id` is the first 12 hex digits of the key's sha256. Two exceptions for a generic name: behind the MAC of a screen last seen within 7 days at another IPv4 address (a range extender that rewrites MACs), the device is another one and gets `<name>@<mac>@<ip>`, while the first keeps its screen (only its own sessions move that screen's address; a device whose IPv4 address changes within those 7 days gets a new screen too); and at a shared address it has no key. A session without a key is inference only: nothing is saved or adopted for it and its size cannot be changed (its screen in GET `/display` has `id` `""` and `savable` false). Hints are matched by MAC, else by IP; when one MAC goes with several IPs among recent hints and screens, the IP must match too. An address is *shared* when screens of two or more names (case aside) were seen at its IPv4 address, with its MAC when both are known, within 7 days: devices behind a router that NATs them (a VPN's subnet router, a second router) all have the router's address and MAC, so they can be told apart only by the names they paired with. No hint is kept for a shared address (POST `/display/hint`, POST `/sunshine/pair`) or taken from one kept there before, and pairing never takes a browser there for the device that pairs.
  - *Kinds* and their target height L in gamepadui CSS lines: `phone` 480, `handheld` 533 (the Steam Deck: 1280x800 at 1.5), `tablet` 880, `laptop` 1000, `monitor` 1200, `tv` 844 (Valve's own TV density) and `unknown` 844 (never smaller than Steam's own without evidence).
  - *Inference*, the first that applies (its `kind_from`; `guess` and `guess_from` are the first without `you`):
    1. `you`: the user's pick (PUT `/display/screens/{id}`, or `kind` at pairing, which the device's first session with a key makes its screen's own pick, so that `auto`, Reset and DELETE undo it like any other); any change of the size pins the kind in effect as the user's, except this session's veto, which is never stored (only the size is).
    2. `name`: a keyword in a non-generic client name, case aside and word-bounded, tried as handheld (`steam ?deck|steamdeck|jupiter|galileo|rog ?ally|rc7[12]l|xbox ?ally|legion ?go|claw|ayaneo|gpd|onexplayer|retroid|odin|switch`), phone (`iphone|pixel(?! ?(tablet|fold))|sm-[san]\d|galaxy ?[sa]\d|oneplus|xperia|phone`), tablet (`ipad|tablet|tab ?s\d|pixel ?tablet|sm-[xtp]\d|fold`), laptop (`macbook|laptop|notebook|thinkpad|xps|zenbook|surface ?laptop|framework|chromebook`), monitor (`imac|desktop|\bpc\b|monitor|mac ?mini|mac ?studio`), then tv (`\btv\b|shield|apple ?tv|chromecast|google ?tv|^aft|bravia|webos|tizen|fire ?tv|living ?room|bedroom|xbox|playstation`).
    3. `browser`: the device's hint (180 days, 24 h when keyed by IP), whose kind POST `/display/hint` took from the User-Agent: TV markers first (`smart-?tv|tizen|web0s|webos|bravia|\baft|crkey|google ?tv|android ?tv|shield|xbox|playstation`) → tv; `iphone`, or `android` with `mobile` → phone; `ipad`, `macintosh` with more than 1 touch point, or `android` without `mobile` → tablet; `steam deck` or `valve` with a CSS screen within 1280x800 (or none known) → handheld; Linux with touch, a dpr of 2 or more and a CSS screen within 1600x1000 → tablet (Chrome on an Android tablet asks for desktop sites as Linux; the Steam Deck's dpr is 1, 1.5 at most); Windows or Linux with touch and a CSS screen within 1280x800 → handheld; other Macintosh, Windows, CrOS or Linux → laptop with a dpr of 1.5 or more and a CSS width of at most 2100, else monitor. A handheld hint yields to `laptop` from rule 4 or 5: a Windows touch laptop's browser reports what a Windows handheld's does, and the hint keeps no User-Agent to tell them apart.
    4. `resolution`: the mode the client asked for, landscape: 1280x800 → handheld; an aspect of 1.85 or more, other than the ultrawides 2560x1080, 3440x1440, 3840x1600, 5120x2160, 3840x1080 and 5120x1440 → phone; 1334x750 and 2208x1242 → phone; the iPad sizes 2732x2048, 2752x2064, 2388x1668, 2420x1668, 2360x1640, 2160x1620, 2048x1536, 2266x1488 and 2224x1668, each also 40 lines shorter (Moonlight's safe area) → tablet; the Mac panels 2560x1664, 2880x1864, 2880x1800, 3024x1964, 3024x1890, 3456x2234, 3456x2160, 2940x1912 and 3420x2224, and the 3:2 panels 2256x1504, 2880x1920, 3000x2000 and 2160x1440 → laptop; the ultrawides → monitor; 3840x2160 → tv; 2560x1440 → monitor; 1920x1200 and 2560x1600 → unknown at 120 Hz or more, else laptop; any other mode says nothing.
    5. `history`: rule 4 on the screen's earlier modes (screens.json keeps 4).
    6. `stream`: 144 fps or more → monitor; 90 fps → handheld; 5.1 or 7.1 audio (the session protocol's `audio`) → tv.
    7. `default`: `unknown`.
  - *Veto*, over every kind but the user's, per session and never stored: a phone, handheld or tablet whose stream is taller than that kind can be (phone 1440, handheld 1600, tablet 2064 lines), or than its hinted panel (CSS h × dpr, plus one CSS pixel), is on a bigger screen (a docked handheld, a laptop on HDMI), so the session uses `tv` with `kind_from` `stream`. A phone's stream taller than its hinted panel but phone-shaped (an aspect of 1.85 or more, which TVs and monitors short of ultrawides do not have) and no wider than that panel (1 % slack) is its own panel above what its browser renders (an Android phone with a resolution switch offers Moonlight its full panel), so it is not vetoed.
  - *Scale*, in integer hundredths rounded half up: H is the height of the scanout mode in use (the mode `begin` ends with; in the scaler the live scanout) and W its width, the short side being H. `L_eff = L × min(1, panel aspect / mode aspect)` when the panel's aspect is known (a hint's CSS screen, or a native-looking mode in the screen's history), else L. Steam's scale is `s = base × size` with `base = H / L_eff` kept within `[H/1350, H/400]` (that band bounds only what vosd infers, never the user's size, so a size adopted from Steam gives Steam's value back), clamped to Steam's slider bounds `[0.5·r, 2.3961·r]` with `r = sqrt(W·H / 1024000)`, then rounded to 0.05 (Steam also clamps it to its own live bounds). Games get `Xft.dpi` = 96·g with `g = min(s/1.2, H/720)` floored to a multiple of 0.25, at least 1, where s is the scale applied (for a `steam_auto` screen Steam's own automatic value); while Steam cannot be read, the computed one, for a `steam_auto` screen `sqrt(W·H / 1,266,000)` to 0.01. The Steam Deck at 1280x800 gets 1.50 and 96, a phone at 2400x1080 2.25 and 144, a 27" monitor at 2560x1440 1.20 and 96, a TV at 3840x2160 2.55 and 192. The constants are one table in Go.
  - *The scaler* is one goroutine of its own (not the composite and HDR watchdog), the only code that talks to Steam's debugger or sets `Xft.dpi`. `begin` never talks to Steam, and its reply and timing do not change: its entry starts a new generation (results of an older one are dropped); once it has learned the client's mode (clients.json) it resolves the screen (key, kind, scale, DPI) under the display lock, so every `session.begin` it publishes carries it; and once the mode is up it hands the scaler what it wants (a PUT or DELETE of the screen made while `begin` switched the display included). `end`, a session vosd drops, a PUT of a screen or of the settings and a resume change what the scaler wants and wake it; it also wakes every 5 s, never acts while a `begin` runs, and checks before and after each call to Steam for the scale that the session and generation are still current. Every scale or DPI it applies is stored on the screen (`ui_scale`, `game_dpi`) and published as `display.changed`. Each round first runs the check of *Steam's sleep*, also with no session and with scaling off. While a session runs with scaling on, each round then:
    1. keeps one connection open to Steam's `SharedJSContext` and reads its display settings (within 1.5 s); while Steam is not ready (`starting`) it tries again next round. For a `steam_auto` screen it turns Steam's automatic scale on. Otherwise, until Steam holds this generation's value, it turns the automatic scale off and sets the manual factor, then reads it back in 50 ms steps for up to 3 s of real time, however long each read takes (setting it once more when the automatic scale is still on, or the value differs, after 1 s, and reading that back at least once); what it reads back is vosd's own value.
    2. adopts a change the user made in Steam: when Steam shows its automatic scale, or a value more than 0.02 from vosd's own, while Steam's display name and process are unchanged, the live scanout is still the session's mode, vosd's last set is 10 s or more ago and two reads 5 s apart agree. The automatic scale becomes `steam_auto` true; a value becomes `size = value / base` (unrounded, clamped to 0.4–2.5) with the kind in effect pinned as `you` and `steam_auto` false, unless that kind is this session's veto: then only the size is kept, the kind stays automatic and the size goes with whatever kind a later session infers. vosd saves it, publishes `display.changed`, logs it once, takes what it saw as its own value and sets nothing more in that session. A move that fails those guards is Steam's own doing (Steam restarted, names another display, the scanout changed, or vosd set its value moments ago), so vosd sets its value again; so it does when Steam clamped the value to the bounds of the last mode and allows more now. Never after a resume, or for the automatic scale while `steam_auto` is true (turning it off and moving the slider is adopted as a size); for a session without a key the change is neither saved nor undone, and holds for that session only.
    3. for 60 s after a set, and then every 30 s, in a round where Steam shows vosd's own value and no change is waiting to be confirmed, sets its value again (the same value) when a laid-out `QuickAccess_*` or `MainMenu_*` view (`innerHeight` over 1) has a `devicePixelRatio` more than 0.01 off, once per view in a generation and only when a read right before still shows vosd's value: Steam lays such views out late, at the old scale, while a view that moved with Steam's own value is the user's change of step 2. That set is not vosd's last set of step 2.
    4. sets `Xft.dpi` on the games' X display, never on Steam's: `STEAM_GAME_DISPLAY_0` from Steam's environment (it must match `^:[0-9]{1,3}$` and differ from Steam's `DISPLAY`, where CEF would scale twice; unknown, it tries again later), whose root `RESOURCE_MANAGER` becomes `Xft.dpi:\t<n>\n` (8-bit STRING) when it is unset or holds only VaporOS's line with another value; anything else there is left alone (logged once). Programs that read it when they start (SDL3 and sdl2-compat of Steam Runtime 3, GLFW, Qt, GTK, Chromium) follow it; Wine and Proton do not (winex11 ignores it, and VaporOS leaves their DPI alone).
  - *Turning it off* (`display.ui_scaling` false) starts a new generation and sets `handback_pending` in screens.json. Whenever Steam answers, also after a reboot or once a stopped Steam is back, the scaler turns Steam's automatic scale on and removes VaporOS's `Xft.dpi` line, then clears the flag.
  - *Resume:* a device that resumes the running app runs no `begin` (see Sunshine below); the Sunshine service tells the display manager, and the scaler neither holds nor adopts Steam's scale until the next `begin`. Meanwhile `steam_ui` is `resumed` (published as `display.changed`), and a PUT or DELETE of the screen is stored for its next `begin` without touching Steam.
  - *Steam's debugger* (see Units) is reachable by root only (see Firewall), and vosd trusts nothing on it. Before it talks to the port, the LISTEN socket of 127.0.0.1:31911 in `/proc/net/tcp` must belong (its inode among a process's `/proc/<pid>/fd`) to a process of uid 1000 whose `comm` is `steamwebhelper` (cached by inode). vosd asks `GET http://127.0.0.1:31911/json/list` (2 s) for the target titled `SharedJSContext` (or `Steam Shared Context presented by Valve™`) whose URL starts with `https://steamloopback.host/`, and for the views whose titles start `QuickAccess_` or `MainMenu_`; it opens `ws://127.0.0.1:31911/devtools/page/<id>` itself (an `id` of `^[A-Za-z0-9-]{1,64}$`, whatever host Steam names), sends no `Origin`, follows no redirect, reads at most 1 MiB per answer or message, and decodes every value typed and clamped. It sends only `Runtime.evaluate` (never `Runtime.enable` or `Console.enable`) of fixed expressions that never wait, with numbers put in as JSON: a read of `window.settingsStore.settings` (`strDisplayName`, `bDisplayIsUsingAutoScale`, `flCurrentDisplayScaleFactor`, `flAutoDisplayScaleFactor`, `flMinDisplayScaleFactor`, `flMaxDisplayScaleFactor`); a set, `SteamClient.Window.SetGamepadUIAutoDisplayScale(false)` then `SetGamepadUIManualDisplayScaleFactor(s)` with s clamped to Steam's bounds; the automatic scale, `SetGamepadUIAutoDisplayScale(true)`; a view's `devicePixelRatio` and `innerHeight`; and, for *Steam's sleep*, a read of `window.SuspendResumeStore` (whether it is there, `suspending`, `GetSuspendResumeState()`, whether `InitiateResume` is a function), whether `SteamClient.Settings.SetSetting` is a function and `window.settingsStore.clientSettings` (`system_idle_suspend_ac_sec`, `system_idle_suspend_battery_sec`), each value only when it has the right type (a number finite, a count whole and within int32) and none of it ever throwing; `SteamClient.Settings.SetSetting("oNwLAA==")` then `SetSetting("mNwLAA==")`, never waiting for what they return; and `InitiateResume()`, called only while `suspending` is true. A missing `SuspendResumeStore` or `SetSetting` never makes scaling `unsupported`. A set or the automatic scale records its generation in `window.__vosScale` and does nothing once a newer one is there. vosd's generations start from the time in milliseconds when vosd starts; when Steam holds a newer one (a clock that went back across a restart of vosd), vosd's continue above it, unless it is 2^52 or more: that marker is not VaporOS's, so vosd's generations stay as they are, `steam_ui` is `no-debugger`, and nothing is set or handed back until Steam has lost it (a restart of Steam). Steam is ready once those settings exist, `bDisplayIsUsingAutoScale` is defined, the display name is set and does not start with `xwayland`, and both setters are functions. When Steam (its process holding `steam.pipe`) has been up for over 3 minutes (since vosd first saw that process) and its debugger failed the first read of 6 rounds in a row (the reads back after a set, moments later, do not count), vosd asks for a Steam restart (`RestartSteam`, "Steam's debugger is gone", which restarts only idle and without a monitor, see *Steam restart*) once per Steam process, and logs who owns the port when that is not `steamwebhelper`.
  - *`steam_ui`* (GET `/display`): `ok` (vosd reaches Steam, which holds vosd's scale, or its own for a `steam_auto` screen), `idle` (no session, or gamescope is down), `starting`, `resumed` (the stream was resumed without a `begin`: vosd holds nothing until the next one), `no-debugger` (also while Steam holds a marker that is not VaporOS's), `unsupported` (the setters are missing) or `off` (`display.ui_scaling` false). `off` goes before `idle`, `idle` before `resumed`, and `resumed` before what the last call to Steam gave.
  - *Limits:* games whose HUD scales with the resolution keep their own UI scale settings; Proton and Wine DPI are left alone; Steam's on-screen keyboard and virtual menus keep the Steam Deck's pixel size (Steam zooms them by 1.5/s); a game already running keeps the DPI it started with; a device that resumes another device's stream keeps that device's Steam scale; rolling back to an older VaporOS leaves Steam on the last manual value until someone changes it; rotating private MAC addresses split one device into several screens; devices behind a router that NATs them are told apart only by their names, and the first of them to pair from a browser there, before two names were seen at that address, can still be named after that browser (type a name when pairing remotely); and it still needs checking on real hardware (the dev VM has no GPU, so Steam never runs there).
- **A Steam game runs** (here and for idle shutdown: one probe, `internal/gameproc`) while a process of `vapor` (the real uid in `/proc/<pid>/status`) is Steam's reaper for an app (`argv[0]`'s base name exactly `reaper`, `argv[1]` `SteamLaunch`, and a non-zero decimal `AppId=`, up to 64 bits, before `--`; gamescope's `gamescopereaper` is not one), or has `SteamAppId` > 0 in its environment, or while `vapor`'s manager has `vos-ext-handoff.service` loaded (`/run/user/1000/systemd/transient/vos-ext-handoff.service` is a regular file, opened through gamerfs: a symlink in any component counts as no unit). An app's tile is a Steam game here too. `gameproc.RunningApps` lists the `AppId=` values of the reapers that run now (each once, as read: an app id, or a shortcut's game id), which Apps matches against each app's shortcut (see Apps, *End of an install run*).
- **Held** (`display.Manager.HoldUnits`): while vosd takes Steam down before a restart or power off of its own (see Extensions, Steam, *Going back*), the policy, sessions (a `begin` waits within its time limit) and Steam restarts start and stop no unit.
- **Steam restart** (`display.Manager.RestartSteam`): when what `vos steam prepare` applies changes under a running Steam (see Extensions, Steam), vosd restarts Steam, only in the gaming state on a box without a monitor (with one, the welcome screen replaces gamescope at the next idle moment, and its next start applies the change), with no session and nothing busy (a game, a download, a Sunshine client), only while `vos-gamescope.service` is active (while it is activating, its prepare step perhaps reading the old file, or deactivating, it looks again later; inactive or failed, its next start runs prepare, so nothing is restarted, though a `dispatcher` that turned false has vosd run prepare once the unit is down, see Extensions, Steam), and only when the display policy is not switching (it never waits for it); not at all when gamescope's unit last started (its start job, `InactiveExitTimestamp`) after the change. With a process holding `~/.steam/steam.pipe` it runs `steam -shutdown` as `vapor` with that process's `DISPLAY`, `WAYLAND_DISPLAY`, `GAMESCOPE_WAYLAND_DISPLAY`, `XAUTHORITY` and `DBUS_SESSION_BUS_ADDRESS`, for at most 10 s and without holding the display policy: a session that begins meanwhile waits, within its own time limit, until the restart is over and then switches the mode of the gamescope that came back. Steam counts as restarted once that holder's pid or the unit's `ExecMainStartTimestamp` changes (gamescope exits with Steam and `Restart=always` starts both again); after 30 s, without a holder, or when `steam -shutdown` fails or runs out of time, it restarts `vos-gamescope.service` (when the display policy is not switching and the rules above still allow it). Requests made before the restart are one restart; vosd's own come at most once every 10 minutes, a person's (a change made in Apps: adding, renaming or removing an app, *Add to Steam again*) whenever the box is quiet. **Restart Steam** in Apps (POST `/apps/restart-steam`, `display.Manager.RestartSteamNow`) is a person's request *now*, the only one that acts during a session, since the person who presses it usually streams: refused (409 `game-running`) while a Steam game runs (an app's tile included), it otherwise acts as soon as `vos-gamescope.service` is active and no Steam game runs, in the gaming or the streaming state, on a box with a monitor too, whatever a download or a Sunshine client says, and with the other rules above (the policy not switching, no restart already running). A game that starts first holds it back and turns it into an ordinary person's request, which waits for no session and nothing busy, so it never fires in the middle of a later session (the press itself was refused while a game ran). Its dialog warns that Steam reloads and the picture goes dark for a moment; during a session vosd publishes `steam.restarting` `{"until"}` before it shuts Steam down (until: the shutdown's 10 s, Steam's 30 s and `begin`'s 75 s from then), so vosd's Sunshine freeze watchdog (repeated "Couldn't get drm fb", which ends the app and restarts Sunshine) takes the capture's missing picture for no frozen stream until then (at most 3 minutes) or until `steam.restarted`, which vosd publishes once the attempt is over; it then applies the session's mode and HDR to the gamescope that came back, as `begin` does, and the scaler sets the screen's scale again. Plane errors that go on after that window are a frozen stream as before. With gamescope down (the welcome screen) there is nothing to restart: its next start runs prepare. vosd's first gamescope start waits up to 5 s for `/var/lib/vos/ext/steam.json` to name the boot report's set, so prepare sees this boot's extensions.
- **Steam's sleep** (`internal/display`, `steampower.go`, run by the scaler): Steam's own idle sleep and its Sleep entries (the power menu, the power button's chord) can never suspend VaporOS. Steam asks logind to (`login1.Manager.Suspend` as `vapor`), and logind refuses: no polkit rule grants it, since VaporOS never suspends. No resume ever follows, so Steam's interface stays black in its suspend screen until Steam restarts. So vosd, over Steam's debugger (see *Scaling*, *Steam's debugger*):
  1. keeps Steam's client settings `system_idle_suspend_ac_sec` and `system_idle_suspend_battery_sec` at 0 ("Never"): whenever a read shows either is not 0, or once per Steam process when Steam does not show one of them, it sets both through `SteamClient.Settings.SetSetting`, as Steam's own setting does, with the fixed messages `oNwLAA==` (a `CMsgClientSettings` with field 24004, varint 0) and `mNwLAA==` (field 24003, varint 0), at most once a minute per Steam process, and logs the old values once per process. VaporOS's idle shutdown (GET `/power`) is the one idle policy. Steam keeps neither setting in its files while it is at its default (3600 s on AC), so `vos steam prepare` cannot set it, and vosd never edits Steam's files for it.
  2. wakes an interface stuck asleep: when `window.SuspendResumeStore.suspending` is true on reads at least 5 s apart and its `GetSuspendResumeState()` is 0 or 1 (Invalid or Complete: Steam's preparation for the suspend is over; 2 to 5 mean its cloud sync or a game still holds it), or it has stayed true for 2 minutes whatever the state, vosd calls `InitiateResume()` once for that episode (until a read shows Steam awake again) and logs it.
  3. asks for a Steam restart (`RestartSteam`, "Steam is stuck asleep", which acts only as *Steam restart* allows) once per Steam process when the store has no `InitiateResume`, or when Steam is still suspending on two of its looks after vosd woke it (a session's next two rounds; without one, about a minute).

  It looks every scaler round during a session and at most every 30 s without one, in the gaming state while Steam runs (a process holds `steam.pipe`), whatever `display.ui_scaling` says, and never while a `begin` or a policy apply holds the display's operation lock. Before it acts on a read it checks again that the box is still in the gaming state, the same Steam process runs and no `begin` or policy apply holds that lock. It checks no session or generation, and it stores and publishes nothing for what it sets. Its reads never count toward "Steam's debugger is gone" and never change `steam_ui`; a failed call is logged at most once per Steam process or episode.

Sunshine is VaporOS's own build (`forks/`, built by `build/forks.sh` into the image's `[vaporos]` repo): upstream Sunshine at the commit in `forks/sources` plus `forks/sunshine/*.patch`, which adds the **PyroWave** codec, an intra-only wavelet codec for wired gigabit networks (`pyrowave`, Themaister's library, from the same file):
- Wire format: `x-nv-vqos[0].bitStreamFormat` 5 (3 and 4 are upstream's MPEG-2 and H.263+). serverinfo's `ServerCodecModeSupport` carries `0x10000000` (PyroWave 4:2:0) and `0x20000000` (4:4:4), and RTSP DESCRIBE `a=rtpmap:98 PYROWAVE/90000`. A client that asks for it while it is off gets 400; 4:2:0 needs an even width and height.
- Every frame is one PyroWave frame sent as an IDR frame (frame type 2), without FEC; IDR and reference-frame-invalidation requests change nothing. Loss is handled as PyroWave's own streamer does: each PyroWave packet fills exactly one network packet (`packetSize + 16 - 32` bytes, the first one after the 8-byte frame header), zero padded, so a lost network packet costs only the 32x32 blocks in it; the packets holding the start-of-frame header and the coarsest level (PyroWave's two "pristine" bands) are sent a second time at the end of the frame. The rate control aims at the client's bitrate (capped by `max_bitrate` when set) divided by the frame rate, for the bytes sent: padding and copies included. Its packets are paced at 80% of the speed of the host's link to the client, at most 1 Gbit/s (other codecs: 80% of 1 Gbit/s), and its bitrate keeps the share upstream trims for FEC.
- The client (moonlight-common-c) fills a lost packet of a PyroWave frame with zeros under the headers it would have had (a lost first packet gets its frame header back) instead of dropping the frame, and does not trim the last packet. For PyroWave it asks for a video receive buffer of 5120 packets (about 7 MB, the most macOS allows by default) instead of 2048, and on macOS runs the receive thread at the user-interactive QoS class. Moonlight keeps every intact block once (zero words are padding: a block with an empty ballot is never sent) and decodes the frame when PyroWave allows it, every block of the coarsest level and 90% of all blocks; otherwise the last frame stays on screen.
- Encoding: the KMS DMA-BUF is imported into PyroWave's own Vulkan device; one compute pass copies the visible display and draws the cursor plane into it, and PyroWave scales it to the client's size and converts it to BT.709 YCbCr (the client's range; SDR only, no HDR is advertised). The frame budget is the client's bitrate (capped by `max_bitrate` when set) divided by the frame rate.
- `pyrowave_mode` (0 auto, 1 off, 2 on) is not in the template: auto advertises PyroWave whenever its probe passes on the capture GPU.
- The Moonlight side is `forks/moonlight-qt` and `forks/moonlight-common-c` (`VIDEO_FORMAT_PYROWAVE` `0x01000000`, `_444` `0x02000000`); each release carries `moonlight-pyrowave-macos.dmg`, `moonlight-pyrowave-windows-x64.zip` and `moonlight-pyrowave-x86_64.AppImage` when `.github/workflows/clients.yml` built them.

gamescope is VaporOS's own build too: upstream at the commit in `forks/sources` (the 3.17.0 tag) plus `forks/gamescope/*.patch`. Upstream listens to a pointer's relative motion only, so an absolute pointer's position never reached the cursor: Sunshine's absolute mouse (`libvirtualhid Mouse (Absolute)`), which is all Moonlight on a phone sends in its touchscreen mode, clicked wherever the cursor last was. The patch places the cursor from absolute motion as gamescope places a touch (a fraction of the output, mapped into the focused window), without the touch's click. Native touch (`libvirtualhid Touchscreen`, from clients that send it) needs no patch: gamescope's default touch mode moves the cursor there and holds the left button.

Sunshine renders from `/usr/share/vos/sunshine.conf.tmpl` into `~vapor/.config/sunshine/sunshine.conf`:
- `capture = kms`, `encoder = vulkan`, `adapter_name = <render node of the virtual connector's card>`, `output_name = <virtual connector name, e.g. DP-1>` (Sunshine's KMS capture matches connector names; a number would mean "n-th active plane", which shifts while the welcome screen lights other outputs)
- `origin_web_ui_allowed = pc`, `upnp = disabled`, `system_tray = disabled`, `gamepad = xone`
- `vk_quality = balanced`, `vk_tune = 2` (low latency), fixed: Vulkan's quality level halves the frame rate of 4K AV1 and HEVC on RDNA 4 for no visible gain
- `global_prep_cmd = [{"do":"/usr/bin/vos session begin","undo":"/usr/bin/vos session end","elevated":false}]`. Sunshine runs prep commands on launch only, so a resumed stream keeps the mode, HDR and interface size it was launched with; vosd publishes a `system.message` that says so when it sees a resume (a client connects with no `session.begin` since the last one left), and the Sunshine service tells the display manager (see Display policy, *Scaling*).

`~vapor/.config/sunshine/apps.json`: `"Steam"` (no command), then per installed game `{"name","detached":["/usr/bin/vos session launch steam://rungameid/<id>"]}`, then the apps of the extensions mounted and still wanted and the apps of Apps (as steam.json has them, see Extensions, Steam, and Apps): per shortcut whose game id `vos steam prepare` recorded and did not mark deleted (its record, read through gamerfs; where accounts differ, the id VaporOS gave the shortcut, else the lowest account's) `{"name":<the shortcut's name>,"detached":["/usr/bin/vos session launch steam://rungameid/<game id>"]}` with the game id as an unsigned 64-bit decimal (unless its extension's helper adds an entry of the same name, case aside, which stands for it), then the entries their helpers add (`SteamParts.SunshineApps`, such as TruckersMP's multiplayer start), never `cmd`. Names stay unique (a game's gains ` (<id>)`, an extension's ` (2)`, ` (3)`, …), and `$` is written `$$` in names and in the extensions' commands.

**Firewall** (nftables, input policy drop):
- accept lo, established and related (invalid dropped), ICMP/ICMPv6, udp 5353, udp 67-68, udp 546 from fe80::/10 (DHCPv6 replies);
- tcp 80 (and 443 if HTTPS) from private ranges;
- Sunshine tcp 47984, 47989, 48010 and udp 47998-48000;
- tcp 22 only while SSH is enabled;
- the running extensions' ports (`/var/lib/vos/ext/ports`, see Extensions)
  from the private ranges only (`allow_lan`: the `lan4`/`lan6` sets), whatever
  `web.allow_public` says. Each line must be exactly `tcp <port>`,
  `udp <port>` or `tcp <port> upstream <upstream port>`, both 1024-65535
  without a leading zero and neither a reserved port (47990, 31911), at
  most 64 lines; one that is not (a blank line too), and the file opens
  nothing and adds no upstream rule.
  The upstream is never opened.

Output (policy accept): what leaves through `lo` passes the `upstream`
chain, where for each `upstream <port>` of the ports file a TCP packet to
that port from a socket whose owner (`meta skuid`) is not root is rejected
with a TCP reset. Only root (vosd, which guards the web UI it proxies)
reaches an extension's own server on its upstream port; a game or anything
else running as `vapor` does not. Other loopback ports of an extension's
service are not covered (as coolercontrold 5.0's read-only gRPC port was,
see Extensions). Packets without a socket are not matched. The chain also has
one rule of its own, written in its body in `nftables.nft` (never by
`vos-firewall`, so it holds whatever the ports file says):
`tcp dport 31911 meta skuid != 0 reject with tcp reset`, so only root
(vosd) reaches Steam's debugger (see Units, Display policy, *Scaling*),
which would give any process of `vapor`, every game included, all of
Steam's client API.

Reserved ports: 47990 (Sunshine's admin UI and API, which vosd reaches over
loopback) and 31911 (Steam's debugger) are never opened and are never an
extension's port or upstream: the descriptor check, the ports file and
vosd's listeners for extension web UIs (all through
`descriptor.ReservedPort`) and `vos-firewall`'s check of the file refuse
them. Neither is ever reachable from outside, and 31911 not from `vapor`
either.

**Network** (NetworkManager, `/usr/lib/NetworkManager/conf.d/50-vos.conf`; Wi-Fi through iwd; DNS through systemd-resolved):
- NetworkManager, not networkd, because Steam's SteamOS first-run setup and its network settings list and join networks over NM's D-Bus API.
- Wired ports get NM's automatic DHCP profile; route metric 100 wired, 600 Wi-Fi.
- `ipv4.dhcp-client-id=mac`, so the installer and the installed system get the same address (networkd's `ClientIdentifier=mac` before it sent the same one).
- `hostname-mode=none` (vosd owns `/etc/hostname`), `ethernet.wake-on-lan=ignore` (`50-vos-wol.link` sets it), no connectivity check.
- Networks joined in Steam are saved in `/etc/NetworkManager/system-connections/`, kept by the `/etc` overlay.
- `/usr/share/polkit-1/rules.d/50-vos-networkmanager.rules` grants every `org.freedesktop.NetworkManager.*` action to `vapor`, which has no seat session.

**SteamOS helpers** Steam runs with `-steamos3` and calls SteamOS's helpers, which VaporOS ships as stubs in `/usr/bin` and `/usr/bin/steamos-polkit-helpers/` (`polkit-helpers/` below). None of them goes through pkexec as SteamOS's do; each runs as `vapor`.
- `steamos-update` exits 7 (no update; VaporOS updates through vos) and `steamos-select-branch -c` prints `stable`. Steam checks for and applies OS updates through `polkit-helpers/steamos-update`, which runs `/usr/bin/steamos-update` with the same arguments; without it, first-run setup stops at "Unable to download the required update (2)".
- `polkit-helpers/steamos-set-timezone <Area/City>` runs `timedatectl set-timezone`, as on SteamOS, so a zone picked in Steam's first-run setup or settings replaces the installer's and is kept by the `/etc` overlay. `/usr/share/polkit-1/rules.d/50-vos-timedate.rules` grants `vapor` `org.freedesktop.timedate1.set-timezone` and no other timedated action (not the clock, NTP or the RTC).
- Steam Deck firmware, which Steam checks on every update check ("Error: YieldingCheckForUpdateBIOS: update check error" without the stubs): `polkit-helpers/jupiter-biosupdate` exits 0 and `polkit-helpers/jupiter-dock-updater` exits 7, each its updater's "no update" (Valve's BIOS updater exits 7 when it has one, the dock updater 0). `jupiter-initial-firmware-update` exits 0: no day-one firmware update, which only the Steam Deck OLED needs.
- `polkit-helpers/steamos-devkit-mode --disable` exits 0, since there is no devkit service to stop; `--enable` exits 1.
- `steamos-session-select`, which Steam runs as `steamos-session-select plasma` for Switch to Desktop in its power menu, changes nothing: it exits 0 for `gamescope` or no argument and 1 for any other session, since VaporOS has no desktop. Steam stays in gaming mode; no flag hides the entry.
