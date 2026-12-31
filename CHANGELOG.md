# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.8.0] - 2026-12-31

### Added

- **Health page**: one check of the whole system – RAID, disks (SMART and temperature), free space, Samba and NFS, shared folders, SMB users, AD/LDAP, memory, pending updates, patch automation, HTTPS certificate and the Proxmox host with its agent. Every problem comes with a hint what to do and a link to the right page; the dashboard shows a notice when something needs attention

### Fixed

- SMB users: existing accounts with capital letters or dots in the name (e.g. *Philipp*) were listed, but changing the password, enabling, disabling, repairing and deleting them failed with *user not found*. On the Proxmox host this needs the host agent of this version (*Update → Proxmox host agent*)
- SMB users: adding *philipp* although *Philipp* exists changed the password of *Philipp*, created an unused Linux account and then showed a misleading error about the passdb backend. It is now refused before anything is changed

## [0.7.0] - 2026-12-28

### Added

- **RAID can be managed in the web UI**: add, replace and remove disks, check and repair, change the number of disks, use larger disks, extend the file system, rebuild speed, bitmap, and create, find, start, stop and delete arrays – for every mdadm array of the Proxmox host, no matter how it was created. Disks in use are never offered, old data must be confirmed before it is erased, and a disk the array still needs cannot be removed. Needs the host agent of this version (*Update → Proxmox host agent*)
- **The installer creates the container**: the one-liner on the Proxmox host now asks for everything (ID, host name, template, storage, disk, CPU, memory, bridge, VLAN, DHCP or static IP, paths to share, HTTPS, admin login), shows a summary and then creates the container and installs LocoStor into it. Existing containers still work; `sh -s -- new` skips the selection
- **Automatic releases**: a new version section in `CHANGELOG.md` on `main` is tagged and released by itself (workflow *Auto release*); a tag whose release failed is released again on the next run

### Fixed

- RAID: an array with more missing disks than its level can lose is now reported as *failed* instead of *degraded*, and a slot that is being rebuilt is no longer shown as missing
- Installer: with the storage for container templates disabled it claimed that no storage allows templates; it now names the disabled or inactive storage and how to enable it, before asking any questions
- Installer: the HTTPS choice was ignored and ended up as the admin username; containers with snapshots were rejected; without a terminal it stopped without a message
- Notification history: two alerts sent at the same time could save the history file in the wrong order, so the older state won
- Installer: no more `perl`/`locale` warnings when the host's language is not installed in the container

## [0.6.0] - 2026-12-12

### Added

- **Sign in with Microsoft 365** (single sign-on with Entra ID): an assistant under *Settings* needs only one sign-in of a Microsoft 365 administrator and then sets up everything by itself through Microsoft Graph – the app registration *LocoStor (hostname)* with the LocoStor logo and the redirect address, a client secret, the enterprise app with *Assignment required*, admin consent for `openid profile email User.Read` and the app role *LocoStor administrator* for the administrator. The login page then offers *Sign in with Microsoft* (authorization code flow with PKCE, verified ID token, only users with the role). More users or groups are assigned in Entra ID; running the assistant again renews the secret and adds further addresses

## [0.5.2] - 2026-12-11

### Security

- Automatic security release: rebuilt with go1.26.12 and updated Go modules (fixes: GO-2026-7037 GO-2026-7038 GO-2026-7039 GO-2026-7049 GO-2026-7051 GO-2026-7052 )

## [0.5.1] - 2026-11-24

### Fixed

- **SMB users could not be created with a password manager (e.g. Bitwarden)**: an autofilled user name with uppercase letters, dots or an `@`, or an empty *Repeat password*, made the browser silently block *Save* (its hint bubble was hidden behind the password manager). The dialog now checks the input itself and shows the problem in the dialog. Spaces around the user name are removed and uppercase letters are turned into lowercase, and the values are read directly from the fields, so autofill that sends no input events also works

### Changed

- Updated build dependencies (Svelte 5.59, Vite 8.3, Tailwind CSS 4.3.5) and GitHub Actions

## [0.5.0] - 2026-11-24

### Fixed

- **SMB shares were read only no matter how they were set up**: Samba allowed writing, but the share folder (usually `root:root 755`) did not. New option *Fix folder permissions* (on by default for new shares): the folder gets read/write rights for the group `locostor` via POSIX ACLs (fallback: group ownership + group bits), new files inherit them, and Samba sessions use this group (`force group`). Who may read or write is decided only by the share settings. Shares where the folder would block writing show a warning with a *Fix now* button
- **SMB users**: creating a user now checks that it really shows up in Samba's user database, enables the account and handles an existing group of the same name; the list shows why a user cannot log in (Linux account missing, account disabled) with a *Repair* button
- Group list for share access also shows domain groups with high IDs

### Added

- **Share access per user and group**: *read & write*, *read only* or *denied* for every user and group (`@group`), plus a default for all other SMB users and for guests – rendered as `read list`, `write list`, `invalid users` and `valid users`; existing shares (also on the Proxmox host) are read back the same way
- **Test login** for SMB users: logs in to the local Samba like a Windows PC and lists the shares the user sees, with an explanation for errors
- Enable/disable SMB users
- **Samba in the network**: set the server name (`\\NAS2`), workgroup and description for the container and the Proxmox host; *Automatic* visibility (default in the container) announces the server only while something is shared – without shares the container's Samba is stopped and no longer shows up as a second server; *Always visible* and *Hidden* modes; remove the default printer shares; WS-Discovery (`wsdd`) is configured with the Samba name
- **Patch automation**: a daily run (time configurable) installs updates of the container (`apt-get update` + `upgrade`, or security updates only), checks or updates the Proxmox host (`dist-upgrade`), keeps the host agent in sync and installs new LocoStor releases. *Update now* runs the same on demand
- **Live terminal** for updates and other long tasks (folder permissions, domain join, package installs): output streams into the web UI like a shell and survives page reloads and LocoStor's own restart; task log with all recent runs
- **Notifications** (Integrations → Notifications): RAID degraded/rebuilding/failed/recovered, SMART warnings and failing disks, disk temperature, full filesystems and update results
  - E-mail assistant: detects the provider from the address (also Microsoft 365 / Google Workspace on own domains via MX, others via the Thunderbird database) with presets for Microsoft 365/Outlook.com, Gmail, WEB.DE, GMX, Telekom, IONOS, STRATO, iCloud, Yahoo, Posteo, mailbox.org, freenet
  - *Sign in with Microsoft* (device code) and *Sign in with Google* – no mail password stored; app registrations can be built into releases or entered by the user
  - Telegram: create a bot with @BotFather, paste the token, open one link (or scan the QR code) – the chat is detected automatically; groups work too
- **Passkeys**: sign in with Face ID, Touch ID, Windows Hello, a phone or a security key (WebAuthn, ES256/EdDSA/RS256); manage them under Settings
- **Active Directory and LDAP** (Integrations → AD / LDAP): join an AD domain as member server (winbind, Kerberos) or use OpenLDAP with the Samba schema (ldapsam + nslcd); packages are installed and the steps shown live
- **Integrations** menu section
- Repository automation: Dependabot (daily, merged automatically after CI), a daily vulnerability scan of the latest release binary that builds a patch release by itself when Go or a module has a security fix, and an issue when that is not enough

### Changed

- Releases are built with the newest Go patch version (the build used Go 1.26.0 so far, which had known vulnerabilities in the standard library); Go modules updated
- The installer adds `acl`, `smbclient` and `wsdd`; the host agent installs `acl` if missing
- The host agent reports its features; the UI asks to update an older agent before editing access rights

## [0.4.0] - 2026-10-04

### Added

- Shares of the Proxmox host itself: SMB shares (smb.conf), Samba users and kernel NFS exports (`/etc/exports`, `/etc/exports.d`) of the host are shown and can be added, edited and removed from the web UI
- Host changes are made in place – only the affected `[section]` or export line is rewritten, comments and everything else stay; the host keeps owning its config, so manual edits keep working
- Every host change is checked first (`testparm`, `exportfs -ra`), backed up (last 5 kept) and rolled back if the service rejects it
- `locostor host-agent`: small service on the Proxmox host, reachable only through a Unix socket bind-mounted into the container; the installer sets it up when run on the host
- "Proxmox host / This container" tabs on the SMB, SMB users and NFS pages; dashboard counts host shares and shows host services
- Update page shows the host agent version and can update it

### Changed

- Detected sections end at their last setting, so comments above the next section stay where they are

## [0.3.0] - 2026-09-26

### Added

- Login with username and password
- Two-factor login with authenticator apps (TOTP) and ten single-use recovery codes
- Settings: change username, set up / turn off two-factor login, new recovery codes
- `locostor passwd -user NAME`, `locostor mfa-reset` and `locostor tls self-signed|files|off`
- Installer asks how the web UI is reached (continues with HTTP on 8080 after 10 seconds): plain HTTP for an external reverse proxy, built-in HTTPS with a self-signed or own certificate, Caddy, or Nginx Proxy Manager in the container
- Built-in HTTPS with redirect from ports 80 and 8080
- Live update progress: steps, download progress and log; the page reloads once the new version runs
- About page with links to the repository, documentation, changelog, releases and issues
- SECURITY.md

### Changed

- Detection of existing SMB shares asks Samba (`testparm`), so shares from includes, the registry and `net usershare` are found; NFS detection reads `%dir`, relative `%include`, `/etc/exports.d` and no longer gives up on a file with a syntax error
- Share pages show which sources were searched and any problems found
- Sessions survive restarts, so an update no longer logs you out
- Logo and icons get versioned file names, so browsers never show stale ones
- SMB user passwords need at least 8 characters

### Security

- Brute-force protection per client and globally; timing-safe login checks
- Session tokens stored hashed; cookies `Secure` behind HTTPS proxies
- Content-Security-Policy, HSTS (with HTTPS), COOP/CORP, Permissions-Policy, `no-store` for API responses
- CSRF protection extended to the login and checked against the `Origin` header
- Shares may no longer point at system directories (`/`, `/etc`, `/root`, `/proc`, …), also via symlinks
- smb.conf options that run commands (`preexec`, `* command`, `* script`, `magic script`, …) are refused
- smartctl device names are validated; update downloads are size-limited
- HTTP server timeouts; TLS 1.2 minimum

## [0.2.0] - 2026-09-26

### Added

- One-line installer on the Proxmox host: detects mdadm arrays, bind-mounts them, passes member disks through for SMART, allows raw disk access and installs LocoStor into an existing container
- Detection of existing shares in `smb.conf` (and its includes), `ganesha.conf` and `/etc/exports`, with one-click takeover (original file is backed up)
- Additional smb.conf options per share ("More options")
- Hidden SMB share names ending in `$`
- Logo, favicon and app icons

### Changed

- New look based on the logo: gold accent, blue-black dark theme, calmer dashboard
- Installer works without `curl` (falls back to `wget`) and writes the systemd unit itself

## [0.1.0] - 2026-09-26

### Added

- SMB share management (Samba) with validation via `testparm` and live reload
- SMB user management (add, change password, remove)
- NFS export management (NFS-Ganesha) with client lists, access, squash and NFSv3/v4
- Read-only RAID status from `/proc/mdstat` and sysfs, including rebuild progress
- SMART overview and attribute details via `smartctl` JSON, USB disks via `-d sat`, standby disks are not woken up
- Self-update from GitHub Releases with SHA-256 verification and one-click rollback
- Dashboard with storage usage, services, RAID and disk health
- Password login, dark mode, responsive layout
- Demo mode (`-demo`) with fake data
- Installer script, systemd unit and Proxmox setup guide
- GitHub Actions for CI and releases (linux/amd64, linux/arm64)

[Unreleased]: https://github.com/Phydran6/LocoStor/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/Phydran6/LocoStor/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/Phydran6/LocoStor/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/Phydran6/LocoStor/compare/v0.5.2...v0.6.0
[0.5.2]: https://github.com/Phydran6/LocoStor/compare/v0.5.1...v0.5.2
[0.5.1]: https://github.com/Phydran6/LocoStor/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/Phydran6/LocoStor/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Phydran6/LocoStor/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/Phydran6/LocoStor/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Phydran6/LocoStor/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/Phydran6/LocoStor/releases/tag/v0.1.0
