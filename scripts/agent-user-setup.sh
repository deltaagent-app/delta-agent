#!/usr/bin/env bash
# Root setup or removal of Delta Agent's separate task-agent OS user
# ([agent_user] in config.toml). Run it as the operator through sudo:
#
#   sudo scripts/agent-user-setup.sh [--agent NAME] [--view DIR] [--disable-interop] [--dry-run]
#   sudo scripts/agent-user-setup.sh --remove [--agent NAME] [--view DIR] [--dry-run]
#
# It creates an account that is not in docker or sudo, lets the operator (and
# only the operator) start processes as it without a password, mounts a view
# of its home the server can read, and on WSL keeps it away from interop and
# the Windows drives. It is idempotent; run it again after a change.
# --remove undoes it: stops and removes the units, unmounts the view, removes
# the sudo rule and deletes the account and its home.
# `delta-agent doctor` verifies the result.
set -euo pipefail

agent=""
view=""
disable_interop=0
dry=0
remove=0
while [ $# -gt 0 ]; do
  case "$1" in
    --agent) agent=$2; shift 2;;
    --view) view=$2; shift 2;;
    --disable-interop) disable_interop=1; shift;;
    --remove) remove=1; shift;;
    --dry-run) dry=1; shift;;
    -h|--help) sed -n '2,15p' "$0"; exit 0;;
    *) echo "unknown argument: $1" >&2; exit 2;;
  esac
done

if [ "$(id -u)" != 0 ]; then
  echo "run with sudo: sudo $0 $*" >&2
  exit 1
fi
operator=${SUDO_USER:-}
if [ -z "$operator" ] || [ "$operator" = root ]; then
  echo "run through sudo from the operator's account (SUDO_USER is not set)" >&2
  exit 1
fi
op_uid=$(id -u "$operator")
op_gid=$(id -g "$operator")
op_group=$(id -gn "$operator")
op_home=$(getent passwd "$operator" | cut -d: -f6)
# Resolve paths without running the checkout's binary as root.
bin="$(cd "$(dirname "$0")/.." && pwd)/bin/delta-agent"
[ -x "$bin" ] || bin=$(command -v delta-agent || true)
[ -x "$bin" ] || { echo "build delta-agent first (make build-go)" >&2; exit 1; }
selection=$(sudo -u "$operator" -H -- env XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$op_home/.config}" XDG_DATA_HOME="${XDG_DATA_HOME:-$op_home/.local/share}" "$bin" paths --config "${DELTA_AGENT_CONFIG:-}")
config=$(sed -n '1p' <<<"$selection")
data_dir=$(sed -n '2p' <<<"$selection")
if [ -z "$agent" ]; then
 agent=delta-agent-runner
fi
home_unit=delta-agent-home.service
guard=delta-agent-wsl-guard
rule=delta-agent-runner
[ -n "$view" ] || view=$data_dir/agent-home
case "$agent" in
  ''|root|"$operator") echo "the agent user must be a separate account" >&2; exit 2;;
esac

# Neither a matching filename nor an existing account establishes ownership.
for path in "/etc/systemd/system/$home_unit" "/usr/local/sbin/$guard" \
  "/etc/systemd/system/$guard.service" "/etc/systemd/system/$guard.timer" "/etc/sudoers.d/$rule"; do
  if [ -L "$path" ] || { [ -e "$path" ] && ! grep -Eq '^# Managed by (Platform|Delta Agent) scripts/agent-user-setup[.]sh$' "$path"; }; then
    echo "refusing to change an unrecognised file: $path" >&2
    exit 1
  fi
done
if [ -e "/etc/sudoers.d/$rule" ]; then
  grep -Fxq "$operator ALL=($agent) NOPASSWD:SETENV: ALL" "/etc/sudoers.d/$rule" || {
    echo "existing sudo rule belongs to another account. Check --agent" >&2
    exit 1
  }
elif [ "$remove" = 1 ] && id "$agent" >/dev/null 2>&1; then
  echo "cannot verify the account without its managed sudo rule" >&2
  exit 1
fi

run() {
  echo "+ $*"
  [ "$dry" = 1 ] || "$@"
}
write() { # write PATH MODE, content on stdin
  local path=$1 mode=$2 tmp
  if [ "$dry" = 1 ]; then echo "+ write $path ($mode)"; sed 's/^/    /'; return; fi
  tmp=$(mktemp "$path.XXXXXX")
  cat >"$tmp"
  chmod "$mode" "$tmp"
  mv "$tmp" "$path"
  echo "+ wrote $path"
}

if [ "$remove" = 1 ]; then
  echo "== stop and remove Delta Agent's agent-user services"
  for unit in ${guard}.timer ${guard}.service ${home_unit}; do
    if [ -f "/etc/systemd/system/$unit" ]; then
      run systemctl disable --now "$unit" || true
    fi
  done

  echo "== unmount and remove the home view $view"
  mounted=0
  if command -v mountpoint >/dev/null 2>&1 && mountpoint -q "$view" 2>/dev/null; then
    mounted=1
  elif [ -r /proc/mounts ] &&
       awk -v p="$view" '$2 == p { found=1 } END { exit !found }' /proc/mounts; then
    mounted=1
  fi
  if [ "$mounted" = 1 ]; then
    if command -v fusermount >/dev/null 2>&1; then
      run fusermount -u "$view" || run umount "$view" || true
    else
      run umount "$view" || true
    fi
  fi
  if [ -d "$view" ] && [ ! -L "$view" ]; then
    run rmdir "$view" 2>/dev/null || true
  fi

  echo "== remove Delta Agent's agent-user files"
  for path in \
    /etc/systemd/system/${home_unit} \
    /usr/local/sbin/${guard} \
    /etc/systemd/system/${guard}.service \
    /etc/systemd/system/${guard}.timer \
    /etc/sudoers.d/$rule; do
    if [ -e "$path" ] || [ -L "$path" ]; then
      run rm -f "$path"
    fi
  done
  run systemctl daemon-reload || true

  echo "== remove the agent account $agent"
  if id "$agent" >/dev/null 2>&1; then
    run userdel -r "$agent"
  fi

  echo
  echo "NOTE  Delta Agent's WSL settings in /etc/wsl.conf ([automount] options with"
  echo "      umask=077 and [interop] enabled = false) are left in place; remove"
  echo "      them by hand, then run 'wsl.exe --shutdown' from Windows to apply."
  exit 0
fi

echo "== packages (acl for setfacl, bindfs for the home view)"
missing=()
command -v setfacl >/dev/null || missing+=(acl)
command -v bindfs >/dev/null || missing+=(bindfs)
if [ ${#missing[@]} -gt 0 ]; then
  if command -v apt-get >/dev/null; then
    run apt-get install -y "${missing[@]}"
  else
    echo "install: ${missing[*]}" >&2
    exit 1
  fi
fi

echo "== account $agent"
if ! id "$agent" >/dev/null 2>&1; then
  run useradd --create-home --user-group --shell /bin/bash --comment "Delta Agent task agents" "$agent"
fi
agent_home=$(getent passwd "$agent" | cut -d: -f6 || true)
[ -n "$agent_home" ] || agent_home=/home/$agent
run chmod 0700 "$agent_home"
for g in sudo admin wheel docker lxd incus-admin libvirt disk adm shadow "$op_group"; do
  if id -nG "$agent" 2>/dev/null | tr ' ' '\n' | grep -qx "$g"; then
    run gpasswd -d "$agent" "$g"
  fi
done
# The agent's git runs in repositories the operator owns.
run sudo -u "$agent" -H git config --global safe.directory '*'

echo "== sudo rule: $operator may start processes as $agent"
# SETENV lets the run wrapper hand the run's environment across with
# --preserve-env. The rule grants nothing to $agent itself. The wrapper also
# starts the task scope's OOM rank keeper through it (/bin/sh -s as $agent:
# only $agent can raise its own processes' oom_score_adj), so a narrower rule
# must keep /bin/sh as well as the agent CLIs.
#
# !use_pty keeps the agent on the pane's own terminal. sudo 1.9.14+ (and
# Ubuntu's sudoers) default to use_pty, which puts the command on a second
# pseudo-terminal behind a sudo relay: herdr then sees only "sudo" in the
# pane's foreground process group, never detects the agent, and agent.start
# times out. use_pty mainly guards the invoking terminal against TIOCSTI
# keystroke injection; Linux 6.2+ with dev.tty.legacy_tiocsti = 0 already
# refuses TIOCSTI without CAP_SYS_ADMIN (checked below).
write /etc/sudoers.d/$rule 0440 <<EOF
# Managed by Delta Agent scripts/agent-user-setup.sh
Defaults>$agent !use_pty
$operator ALL=($agent) NOPASSWD:SETENV: ALL
EOF
[ "$dry" = 1 ] || visudo -cf /etc/sudoers.d/$rule
tiocsti=$(cat /proc/sys/dev/tty/legacy_tiocsti 2>/dev/null || echo unknown)
if [ "$tiocsti" != 0 ]; then
  echo "WARN  dev.tty.legacy_tiocsti is $tiocsti: $agent could inject keystrokes into the pane's shell."
  echo "      Set it to 0 (sysctl -w dev.tty.legacy_tiocsti=0 and a file in /etc/sysctl.d), on Linux 6.2 or later."
fi

echo "== home view $view (the server reads the agent's transcripts here)"
run install -d -m 0700 -o "$operator" -g "$op_group" "$data_dir"
run install -d -m 0700 -o "$operator" -g "$op_group" "$view"
bindfs=$(command -v bindfs || echo /usr/bin/bindfs)
write /etc/systemd/system/${home_unit} 0644 <<EOF
# Managed by Delta Agent scripts/agent-user-setup.sh
[Unit]
Description=Delta Agent: view of $agent's home for $operator
After=local-fs.target

[Service]
Type=simple
ExecStart=$bindfs -f -o allow_other --force-user=$operator --force-group=$op_group --create-for-user=$agent --create-for-group=$agent $agent_home $view
ExecStop=/bin/fusermount -u $view
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF

wsl=0
[ -e /proc/sys/fs/binfmt_misc/WSLInterop ] || grep -qi microsoft /proc/sys/kernel/osrelease 2>/dev/null && wsl=1
if [ "$wsl" = 1 ]; then
  echo "== WSL: keep $agent away from interop, Docker Desktop and the Windows drives"
  # WSL creates /run/WSL (the interop sockets) and Docker Desktop its shared
  # sockets world-reachable at every start; the guard makes them reachable
  # by the operator's group (and docker) only, and re-applies every minute.
  write /usr/local/sbin/${guard} 0755 <<EOF
#!/bin/sh
# Managed by Delta Agent scripts/agent-user-setup.sh
if [ -d /run/WSL ]; then chgrp $op_gid /run/WSL && chmod 0750 /run/WSL; fi
for d in /mnt/wsl/docker-desktop/shared-sockets /mnt/wsl/docker-desktop-bind-mounts; do
  if [ -d "\$d" ]; then
    if getent group docker >/dev/null; then chgrp docker "\$d"; else chgrp $op_gid "\$d"; fi
    chmod 0750 "\$d"
  fi
done
exit 0
EOF
  write /etc/systemd/system/${guard}.service 0644 <<EOF
# Managed by Delta Agent scripts/agent-user-setup.sh
[Unit]
Description=Delta Agent: keep WSL interop and Docker Desktop sockets from other users

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/${guard}
EOF
  write /etc/systemd/system/${guard}.timer 0644 <<EOF
# Managed by Delta Agent scripts/agent-user-setup.sh
[Unit]
Description=Delta Agent: re-apply the WSL socket guard

[Timer]
OnBootSec=5s
OnUnitActiveSec=60s
AccuracySec=5s

[Install]
WantedBy=timers.target
EOF

  conf=/etc/wsl.conf
  [ -e "$conf" ] || run touch "$conf"
  # Windows drives mount as the operator's, mode 0700 (umask=077), instead
  # of world-writable: a file in the Windows Startup folder runs as the
  # Windows user, who can run wsl.exe -u root.
  if grep -q '^\s*\[automount\]' "$conf"; then
    if awk '/^\s*\[/{s=($0 ~ /\[automount\]/)} s && /^\s*options\s*=/{f=1} END{exit !f}' "$conf"; then
      echo "NOTE  $conf already sets [automount] options; make sure they include umask=077"
    else
      run sed -i "/^\s*\[automount\]/a options = \"metadata,uid=$op_uid,gid=$op_gid,umask=077\"" "$conf"
    fi
  else
    printf '\n[automount]\noptions = "metadata,uid=%s,gid=%s,umask=077"\n' "$op_uid" "$op_gid" |
      { [ "$dry" = 1 ] && sed 's/^/    /' || tee -a "$conf" >/dev/null; }
  fi
  if [ "$disable_interop" = 1 ]; then
    if grep -q '^\s*\[interop\]' "$conf"; then
      echo "NOTE  $conf has an [interop] section; set enabled = false in it"
    else
      printf '\n[interop]\nenabled = false\nappendWindowsPath = false\n' |
        { [ "$dry" = 1 ] && sed 's/^/    /' || tee -a "$conf" >/dev/null; }
    fi
  fi
fi

echo "== start"
run systemctl daemon-reload
run systemctl enable --now ${home_unit}
if [ "$wsl" = 1 ]; then
  run systemctl enable --now ${guard}.timer
  run systemctl start ${guard}.service
fi

cat <<EOF

Done. Next:
  1. Sign the agent user in to each CLI it will run, as that user:
       sudo -u $agent -i      # then install/run: claude, codex, opencode, agy
  2. Add to $config:
       [agent_user]
       name = "$agent"
  3. Restart Delta Agent (scripts/restart.sh) and run: delta-agent doctor
EOF
if [ "$wsl" = 1 ]; then
  echo "  4. The Windows-drive change in /etc/wsl.conf applies after 'wsl.exe --shutdown' from Windows."
fi
