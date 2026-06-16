# ECU Modem Monitor Design

## Deployment Environment

This application runs on ECU industrial IoT gateways based on MYiR i.MX6ULL modules (arm based).
The operating system is a Yocto-based embedded Linux distribution using systemd.
The gateway integrates Quectel cellular modules such as EC20 and EC200N.

## Operational Scenario

The gateway is deployed in unattended industrial environments and relies on cellular
connectivity for remote management and data transmission. The application must
continuously monitor modem and network status and automatically recover from failures.
EC20 or EC200 has different ttyUSB port, so before AT command operation ,should find the correct AT port.

## System Constraints

- No hardware SIM card detection signal is available.
- No GPIO-controlled hard reset for the modem.
- Only software reset via AT+CFUN=1,1 is available.
- The application must operate continuously without manual intervention.
- Status information must be written to /run/ecu-modem-monitor/modem-status.json.

## Goals
- Support QMI and ECM modes
- Monitor connection state
- Recover automatically from faults
- Write status to /run/ecu-modem-monitor/modem-status.json
- Read configuration from /etc/ecu/mobile-wan.json

## Architecture
- Config Manager
- Modem Detector
- State Machine
- Recovery Engine
- Status Writer

The service runs one monitor iteration immediately after startup, then polls
every 20 seconds by default. While the modem network remains faulty, the next
poll interval increases linearly by one base interval for each continuous
failure. Static modem facts discovered from the first hardware pass are cached
for the life of the process.

The runtime mobile WAN config currently accepts only:

```json
{
  "enable": true
}
```

If `/etc/ecu/mobile-wan.json` is missing, mobile WAN defaults to disabled.

AT port discovery probes `/dev/ttyUSB0` through `/dev/ttyUSB4` and selects the
first port that answers `AT` with `OK`. Detection prefers QMI when
`/dev/cdc-wdm0` exists; otherwise an ECM network interface such as `usb0` is
used when available.

## States
- Disabled
- NoModem
- NoSIM
- Connecting
- Connected
- Recovering
- Fault

## Recovery Strategies
- Re-dial with `qmicli` and Linux network setup for QMI mode
- Re-dial with DHCP renewal for ECM mode
- CFUN reset
- Structured fault logging through `slog`/journald

## Connection Checks

QMI is connected only when its network interface has an IPv4 address and a
default route, a gateway is known, and that gateway responds through the QMI
interface. Public internet reachability is not required.

ECM is connected only when `AT+CGPADDR=1` reports a modem IP, the ECM Linux
interface has an IPv4 address, and the ECM Linux interface has a default route.
When those conditions are already true, ECM skips SIM and registration checks
for that iteration.

ECM startup initializes automatic ECM/NAT behavior with
`AT+QNETDEVCTL=3,1,1`. The command waits up to two seconds, retries three times,
and waits five seconds after success before normal monitoring continues. A
three-attempt failure is logged as `ecm_init_fault`; normal recovery does not
repeat the initialization command after it succeeds.

## Fault Counting

`failure_count` is one continuous network-fault counter shared across fault
types. A failed iteration increments it once. A normal network snapshot clears
both `failure_count` and `cfun_reset_count`.

The final software reset threshold is `cfun_reset_after=15`. When the threshold
is reached, recovery sends `AT+CFUN=1,1`, clears `failure_count`, and increments
`cfun_reset_count`.

## Fault Order

For QMI, failed link checks are diagnosed in this order:

1. SIM status with `AT+CPIN?`. A non-ready SIM uses `AT+CFUN=0`, waits five
   seconds, then sends `AT+CFUN=1`.
2. Registration with `AT+CEREG?`, falling back to `AT+CREG?`. Registration
   failure uses `AT+CFUN=4`, waits five seconds, then sends `AT+CFUN=1`.
3. QMI dialing with `qmicli` when SIM and registration are ready but the QMI
   link is not connected.

For ECM, failed link checks are diagnosed in this order:

1. SIM status with the same minimum-function CFUN cycle for a non-ready SIM.
2. Modem IP with `AT+CGPADDR=1`. A missing modem IP uses the RF flight CFUN
   cycle.
3. Local Linux network state. If the modem has an IP but the ECM interface lacks
   a local IP or default route, recovery brings the interface up and renews DHCP
   with `udhcpc` or `dhclient`.

Hardware faults such as a missing AT port or missing QMI device are reported as
`modem_hardware_fault` and left to a higher-level supervisor or watchdog.

## QMI Dialing

QMI dialing is implemented inside the Go service and does not require
`/usr/bin/qmi-dial.sh`. The service starts the IPv4 WDS session, reads current
settings with `qmicli`, configures the QMI interface IP, default route, and MTU,
and configures returned DNS servers plus the `~.` routing domain through
`resolvectl`, with `systemd-resolve` as a compatibility fallback.

## Build and Development Workflow

The project must provide a Makefile for local development, testing, formatting,
linting, and building.

The Makefile must support the following targets:

- make build: build the ecu-modem-monitor binary for i.MX6UL
- make test: run all Go unit tests
- make fmt: format all Go source files
- make vet: run go vet
- make clean: remove build artifacts
- make install: install the binary to /usr/bin/ecu-modem-monitor
- make package-check: verify required packaging files exist
