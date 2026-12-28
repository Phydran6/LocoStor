# Proxmox VE setup

LocoStor runs inside a **privileged** Debian or Ubuntu container. The RAID
array stays on the Proxmox host and is bind-mounted into the container; the
disks are passed through so `smartctl` can read them.

The installer does all of that for you.

## Run the installer on the host

Open the shell of the Proxmox **host** (not a container) and run:

```sh
curl -fsSL https://raw.githubusercontent.com/Phydran6/LocoStor/main/scripts/install.sh | sh
```

Press Enter at the first question to create a new container, or enter the ID
of an existing one. To skip that question, append `-s -- new` or `-s -- 105`
to `sh`.

For a new container it asks for the following; Enter accepts the default:

| Question | Default |
| --- | --- |
| Container ID, host name | next free ID, `locostor` |
| root password for the console | none (`pct enter <ID>` always works) |
| Template | newest Debian, downloaded if needed |
| Storage, disk size | first storage for containers, 8 GB |
| CPU cores, memory | 1 core, 1024 MB |
| Bridge, VLAN tag | first bridge, no VLAN |
| IPv4 address, gateway, DNS | DHCP |
| Host paths to share | the mounted mdadm arrays; add others such as ZFS datasets |
| SMART for disks outside the RAID | no |
| How the web UI is reached (see [HTTPS](../README.md#https)) | HTTP on port 8080 (after 10 seconds) |
| Admin username and password | `admin`, no default password |

Then it shows what it is going to do and asks for confirmation. Nothing is
changed before that. It

1. creates the privileged container (with nesting, which systemd in Debian 13
   needs),
2. adds the mount points (`mpN`) and disks (`devN`) to the container,
3. allows raw disk access for SMART (`lxc.cap.drop` override),
4. installs the host agent (`locostor-host.service`) and mounts its socket
   directory `/var/lib/locostor-host` into the container, so the web UI can
   show and edit the host's own SMB/NFS shares,
5. starts the container, installs LocoStor inside and prints the address.

### Existing container

It must be a **privileged** Debian or Ubuntu container (*Unprivileged
container* unticked). It is restarted if its configuration changes, and the
admin login is asked for after that.

Running the installer again is safe: existing settings are kept and
LocoStor is updated to the latest release.

### Without RAID

If no mounted mdadm array is found, the installer lists the other mounted
file systems and asks for the host paths to share (e.g. `/mnt/data`).

## Existing shares

Shares you set up before LocoStor are listed under **Other shares on this
system**. For SMB, LocoStor asks Samba itself (`testparm`) which shares are
active, so shares from includes, the registry and `net usershare` show up
too. For NFS it reads `ganesha.conf` with its `%include`/`%dir` files,
`/etc/exports` and `/etc/exports.d/*.exports`. The list shows which sources
were read and any problems it found.

Click **Take over** to manage one with LocoStor; the original file is backed
up as `<file>.locostor-<date>` first.

Shares on the **Proxmox host itself** are not visible from inside the
container.

## Manual setup

If you prefer to configure the container yourself, add this to
`/etc/pve/lxc/<ID>.conf` on the host (Proxmox VE 8.1+):

```ini
mp0: /mnt/raid,mp=/mnt/raid
dev0: /dev/md0
dev1: /dev/sda
dev2: /dev/sdb
lxc.cap.drop:
lxc.cap.drop: mac_admin mac_override sys_time sys_module
```

and run the same one-liner **inside** the container.

**USB disks** usually need `-d sat`, which LocoStor tries automatically. You
can also pin the list in `/etc/locostor/config.json`:

```json
"smart_devices": [{ "device": "/dev/sda", "type": "sat" }]
```

## Troubleshooting

| Problem | Fix |
| --- | --- |
| Share is read only although "read & write" is set | Turn on *Fix folder permissions* on the share (or press the shield button). The folder on the RAID usually belongs to `root`. |
| SMB user cannot log in | *SMB users → Test login* shows the reason. Users of the container and of the Proxmox host are separate – create the user on the server that has the share. |
| The NAS shows up twice in the network (e.g. LOCOSTOR and NAS2) | Both the host and the container run Samba. Set the name under *SMB shares → In the network*; with *Automatic* the container only appears while it shares something. |
| Passkey button is disabled | Passkeys need HTTPS with a trusted certificate and a host name, not an IP address. |
| Domain join fails | The container's DNS server must be the domain controller: Proxmox → container → DNS. |
| "container is unprivileged" | Run the installer again and let it create a new container. |
| `nfs-ganesha` fails to start | `journalctl -u nfs-ganesha`. With AppArmor errors add `lxc.apparmor.profile: unconfined` to the container config. |
| NFSv3 clients cannot mount | NFSv3 needs `rpcbind`: `apt-get install rpcbind`. NFSv4 works without it. |
| Disk letters changed after a reboot | Run the installer on the host again. |
| Forgot the admin password | `pct exec <ID> -- locostor passwd` |
| Lost the authenticator app | Use a recovery code, or `pct exec <ID> -- locostor mfa-reset` |
| Nginx Proxy Manager does not start | Docker needs nesting: `pct set <ID> -features nesting=1`, restart the container. |
| Logs | `pct exec <ID> -- journalctl -u locostor -f` |

## RAID on the host

The RAID page manages all mdadm arrays of the Proxmox host, whether they were
created with LocoStor, on the command line or by another system, on whole
disks or on partitions. The changes are made by the host agent, so the
installer must have run on the host once and the agent must be up to date
(*Update → Proxmox host agent*).

- **Replace a failed disk**: remove the faulty disk, connect the new one and
  press *Add disk*. The rebuild starts by itself.
- **Replace a working disk**: the *Replace* button in the row of the disk
  copies it while it stays in use, so the redundancy is kept.
- **Extend**: *Add disk*, then *Number of disks*, and when the reshape has
  finished *Extend file system*. With larger disks: replace all of them one
  after the other, then *Use full disk size* and *Extend file system*.

Disks that are mounted, belong to LVM, ZFS, Ceph or another array, or are
passed through to a VM are never offered. Disks with old data must be
confirmed before they are erased. LocoStor refuses to remove a disk the array
cannot do without.

New arrays have no file system; format and mount them on the host and run the
installer again to pass them to the container.

## Shares on the host

Shares that run on the Proxmox host itself (Samba in `/etc/samba/smb.conf`,
kernel NFS in `/etc/exports`) appear in the **Proxmox host** tab of the SMB,
SMB users and NFS pages once the installer has run on the host. LocoStor edits
them in place; the host stays in charge.

| Task | Command on the host |
| --- | --- |
| Agent status / logs | `systemctl status locostor-host`, `journalctl -u locostor-host` |
| Remove the agent | `systemctl disable --now locostor-host && rm /etc/systemd/system/locostor-host.service` |
| Restore a config | copy back `/etc/samba/smb.conf.locostor-<date>` or `/etc/exports.locostor-<date>` |
