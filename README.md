# ECU Modem Monitor

ECU industrial gateway modem monitor for Quectel QMI/ECM cellular modules.

## Layout

- `cmd/ecu-modem-monitor`: service entry point
- `internal/config`: `/etc/ecu/mobile-wan.json` loader
- `internal/modem`: Linux modem and network state detection
- `internal/monitor`: state machine and monitor loop
- `internal/recovery`: standard QMI re-dial, CFUN reset, and structured fault logging
- `internal/status`: atomic status writer for `/run/ecu-modem-monitor/modem-status.json`
- `configs`: example runtime configuration
- `deployments/systemd`: systemd unit template

## Runtime Architecture

The service is organized as a small pipeline:

- `cmd/ecu-modem-monitor` parses flags, loads config, wires the detector,
  recovery engine, status writer, and monitor service.
- `internal/config` reads `/etc/ecu/mobile-wan.json`. The runtime config file
  accepts `enable: true/false` and an optional `at_device`; if the file is
  missing, mobile WAN defaults to disabled.
- `internal/modem` detects hardware and link state. It discovers the AT port,
  detects QMI or ECM mode, checks SIM and registration state, then verifies the
  mode-specific link conditions.
- `internal/monitor` runs the periodic loop, converts each modem snapshot into
  a high-level state, counts consecutive failures, and decides whether recovery
  should run.
- `internal/recovery` executes mode-specific recovery actions such as QMI dial,
  ECM dial, CFUN flight/minimum cycles, and CFUN reset.
- `internal/status` writes the latest monitor result atomically to JSON.

## Monitor Loop

On startup:

1. Parse flags such as `--config`, `--status`, `--once`, `--readonly`, and
   `--version`.
2. Load `/etc/ecu/mobile-wan.json`.
3. Create the Linux detector, recovery engine, state machine, and status writer.
4. Run one monitor iteration immediately, then repeat every 20 seconds by
   default. When a fault count grows, the next interval backs off linearly
   (`20s`, `40s`, `60s`, ...) without a maximum cap. With the default
   `cfun_reset_after=15`, a persistent fault reaches the final CFUN reset level
   in about 40 minutes.

Each monitor iteration runs in this order:

1. Create a modem snapshot.
2. On the first successful hardware pass only, validate the configured
   `at_device` if present; otherwise discover the AT port, modem mode, QMI
   device, and network interface. These values are cached until the process
   restarts, and a detected AT port is written back to the config file.
3. Check whether modem hardware is present.
4. If `enable=false`, write disabled status after hardware detection and skip
   recovery.
5. For ECM mode, check link readiness first. If modem IP, local IP, and default
   route are all present, mark the snapshot connected and skip SIM/registration
   queries for that iteration.
6. If ECM link readiness fails, or for non-ECM modes, query SIM state with
   `AT+CPIN?`.
7. Query registration state with `AT+CEREG?`, falling back to `AT+CREG?`.
8. Check remaining mode-specific link readiness.
9. Update failure count and calculate state.
10. If not `--readonly`, run recovery for failed states.
11. Atomically write the status JSON.

## Detection Flow

AT port discovery scans `/dev/ttyUSB0` through `/dev/ttyUSB4` in order. For each
candidate it sends `AT` and waits up to 2 seconds for `OK`. The first port that
returns `OK` is treated as the AT port.

Mode detection prefers QMI when `/dev/cdc-wdm0` exists. If no QMI device exists
but an ECM interface such as `usb0` is present, the modem is treated as ECM.

QMI is considered connected only when all of these are true:

- The QMI interface has an IPv4 address.
- The QMI interface has a default route.
- The QMI gateway is known from the configured route/current settings.
- `ping -I wwan0 -c 1 -W 2 <gateway>` succeeds.

ECM is considered connected only when all of these are true:

- `AT+CGPADDR=1` reports a non-empty modem-side IP.
- The ECM interface has a local IPv4 address.
- The ECM interface has a default route.

Before ECM link monitoring, the service initializes ECM mode with
`AT+QNETDEVCTL=3,1,1`. Each attempt waits up to 2 seconds for `OK`; success is
followed by a 5 second delay before monitoring continues. If all 3 attempts
fail, the service records an ECM initialization fault and continues monitoring.
After a successful `3,1,1` initialization, normal recovery does not repeat
`QNETDEVCTL`; the automatic ECM/NAT mode is treated as stored by the modem.

Public ping is intentionally not required for `connected`, matching private APN
deployments where internet reachability may be unavailable. QMI only pings the
gateway returned by the mobile data session.

## Recovery Flow

QMI recovery currently follows this order:

- If no AT port or QMI device is available, mark `modem_hardware_fault` and do
  not run a recovery action.
- If SIM is not ready, mark `sim_fault` and run a `CFUN=0` then `CFUN=1` cycle.
- If SIM is ready but registration fails, mark `mobile_network_fault` and run a
  `CFUN=4` then `CFUN=1` cycle.
- If SIM and registration are ready but QMI network is not connected, mark
  `qmi_dial_fault`, start QMI with `qmicli`, read current settings, configure
  `wwan0` IP/default route/MTU, and apply returned DNS servers to
  `systemd-resolved` through `resolvectl` (with `systemd-resolve` as a
  compatibility fallback).
- On the fifteenth consecutive network failure, send `AT+CFUN=1,1`, increment
  `cfun_reset_count`, and clear the network fault count.

ECM recovery currently follows this order:

- If no AT port is available, mark `modem_hardware_fault` and do not run a
  recovery action. Device-level reset is left to the supervisor/watchdog.
- If SIM is not ready, mark `sim_fault` and run a `CFUN=0` then `CFUN=1` cycle.
- If the modem has no `CGPADDR` IP, mark `mobile_network_fault` and run a
  `CFUN=4` then `CFUN=1` cycle.
- If the modem has an IP but the Linux ECM interface has no local IP or default
  route, mark `local_network_fault`, bring the ECM interface up, and renew DHCP
  from the Go service itself.
- On the fifteenth consecutive network failure, send `AT+CFUN=1,1`, increment
  `cfun_reset_count`, and clear the network fault count.

`--readonly` keeps detection and status writing active but skips all recovery
actions.

## Build

```sh
make build
make build-arm
make test
make fmt
make vet
```

`make build` targets the i.MX6UL ARM Cortex-A7 CPU with
`GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0`. The optimized prebuilt artifact
is written to `bin/ecu-modem-monitor` so the Yocto Zeus recipe can install it
directly from the Git repository.

The prebuilt Yocto Zeus recipe is available under [`yocto/`](yocto/README.md).

## Install

```sh
sudo make install
```

The install target places the binary at `/usr/bin/ecu-modem-monitor`, installs the
systemd unit as `ecu-modem-monitor.service`, and installs the example config under
`/etc/ecu/`.

## Deploy

Cross-compile for ARMv7, upload the binary and systemd unit, then enable and
restart the service on the target device:

```sh
make deploy DEPLOY_HOST=192.168.1.234 DEPLOY_USER=ecu
```

Optional parameters include `DEPLOY_PORT`, `INSTALL_DIR`, `SYSTEMD_DIR`, and
`REMOTE_TMP_DIR`. Deployment does not overwrite `/etc/ecu/mobile-wan.json`.
The target device must already provide `qmicli`, `qmi-network`, `resolvectl` or
`systemd-resolve`, and a DHCP client used by ECM mode.

QMI and ECM dialing are implemented by the Go service. QMI uses `qmi-network`
to manage the WDS session lifecycle and `qmicli` to read current settings; it
does not require `/usr/bin/qmi-dial.sh`. ECM brings the detected
ECM interface up, then runs `udhcpc -i <iface> -q -n` or falls back to
`dhclient -1 <iface>`.

## Local check

```sh
make test
go run ./cmd/ecu-modem-monitor -config configs/mobile-wan.example.json -status /tmp/modem-status.json -once
```

Useful flags:

- `--readonly`: monitor and write status without running recovery actions.
- `--version`: print the build version and exit.
