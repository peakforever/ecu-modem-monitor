# Monitor and Recovery Notes - 2026-05-21

This document records the monitoring and recovery decisions discussed on
2026-05-21.

## Common Loop

- The service runs one monitor iteration immediately after startup.
- The base monitor interval is 20 seconds.
- If the network remains faulty, the next interval increases linearly by 20
  seconds:
  - 20s
  - 40s
  - 60s
  - ...
- There is no maximum interval cap.
- `cfun_reset_after` defaults to 15.
- With the 20 second step and threshold 15, a persistent fault reaches
  `AT+CFUN=1,1` at about 40 minutes.

## Fault Counts

- `fault_type` is still reported and used to choose the recovery action.
- Fault counts are not separated by `fault_type`.
- `failure_count` means continuous network fault count.
- One monitor iteration can increment `failure_count` at most once.
- Recovery action failure does not add another count in the same iteration.
- If the network becomes normal:
  - `failure_count` is cleared.
  - `cfun_reset_count` is cleared.
- If `AT+CFUN=1,1` is executed:
  - `failure_count` is cleared regardless of whether the reset fixes the fault.
  - `cfun_reset_count` is incremented.

## Fault Types

The status snapshot can report these fault types:

- `modem_hardware_fault`
- `sim_fault`
- `mobile_network_fault`
- `local_network_fault`
- `qmi_dial_fault`
- `ecm_init_fault`

`fault_type` is diagnostic and action-selecting only. It does not have a
separate counter.

## Hardware Fault

When mobile WAN is enabled, missing modem hardware is marked as
`modem_hardware_fault`.

Examples:

- No usable AT port can be found.
- In QMI mode, the QMI device such as `/dev/cdc-wdm0` is missing.

The service does not try to recover modem hardware faults. These are left for a
higher-level supervisor or watchdog to handle with a device-level reset.

## CFUN Usage

- `AT+CFUN=0 -> AT+CFUN=1`
  - Used for SIM faults.
  - This is intended to reinitialize SIM-related functionality.
- `AT+CFUN=4 -> AT+CFUN=1`
  - Used for mobile network faults after SIM is ready.
  - This is intended to reset RF/network registration/attachment behavior.
- `AT+CFUN=1,1`
  - Used as the final modem software reset.
  - Triggered when `failure_count >= cfun_reset_after`.

## ECM Initialization

ECM mode must initialize the modem with:

```text
AT+QNETDEVCTL=3,1,1
```

Rules:

- Run this during the ECM startup/first monitor path.
- Wait up to 2 seconds for `OK`.
- Retry up to 3 times.
- On success, wait 5 seconds before continuing.
- On three failures, mark `ecm_init_fault`, write a structured error log, and continue
  monitoring.
- After `3,1,1` succeeds, normal recovery must not repeat `QNETDEVCTL`.

The reason is that Quectel `3,1,1` configures automatic ECM/NAT behavior and is
stored inside the modem. It is different from modes such as `1,1,1`, which may
need separate activation.

## ECM Connected Conditions

ECM is connected only when all of these are true:

- `AT+CGPADDR=1` reports a valid modem IP.
- The ECM local interface has an IPv4 address.
- The ECM local interface has a default route.

If all are true, the service marks the snapshot connected and skips SIM and
registration checks for that iteration.

## ECM Fault Order

If ECM is not connected, diagnostics and recovery follow this order. Each step
is a prerequisite for the next one.

1. SIM status
   - Query `AT+CPIN?`.
   - If the result is not ready, mark `sim_fault`.
   - Recovery: `AT+CFUN=0`, wait 5 seconds, `AT+CFUN=1`.
   - Do not continue to modem IP or local network checks.

2. Modem IP
   - Query `AT+CGPADDR=1`.
   - If no valid modem IP exists, mark `mobile_network_fault`.
   - Recovery: `AT+CFUN=4`, wait 5 seconds, `AT+CFUN=1`.
   - Do not continue to local network recovery.

3. Local network
   - If modem IP exists but local IP or default route is missing, mark
     `local_network_fault`.
   - Recovery is implemented in Go:
     - `ip link set dev <iface> up`
     - `udhcpc -i <iface> -q -n`
     - Fallback: `dhclient -1 <iface>`

## QMI Connected Conditions

QMI is connected only when all of these are true:

- The QMI interface, usually `wwan0`, has an IPv4 address.
- The QMI interface has a default route.
- A gateway is known.
- The gateway can be reached through the QMI interface:

```sh
ping -I wwan0 -c 1 -W 2 <gateway>
```

Public internet ping is not required.

## QMI Fault Order

If QMI is not connected, diagnostics and recovery follow this order. Each step
is a prerequisite for the next one.

1. SIM status
   - Query `AT+CPIN?`.
   - If the result is not ready, mark `sim_fault`.
   - Recovery: `AT+CFUN=0`, wait 5 seconds, `AT+CFUN=1`.
   - Do not continue to registration or dial recovery.

2. Network registration
   - Query `AT+CEREG?`, falling back to `AT+CREG?`.
   - If registration is not home or roaming, mark `mobile_network_fault`.
   - Recovery: `AT+CFUN=4`, wait 5 seconds, `AT+CFUN=1`.
   - Do not continue to QMI dialing.

3. QMI dialing and local configuration
   - If SIM is ready and registration is successful but QMI is not connected,
     mark `qmi_dial_fault`.
   - QMI dialing is implemented by the Go service and must not depend on
     `/usr/bin/qmi-dial.sh`.

## QMI Internal Dial

QMI dialing currently does not consider APN. The modem/operator is expected to
select APN automatically.

If APN is needed in the future, it should be configured in a separate APN
configuration file, not in the current mobile WAN enable/config file.

The Go service performs QMI dial using:

```sh
qmi-network --profile=/run/ecu-modem-monitor/qmi-network.conf /dev/cdc-wdm0 start
qmicli -p -d /dev/cdc-wdm0 --wds-get-current-settings
```

`qmi-network` owns and reuses the WDS CID and packet data handle, avoiding
orphaned clients across repeated recovery attempts. The generated profile uses
IPv4 and qmi-proxy.

Then it configures Linux networking:

```sh
ip link set dev wwan0 up
ip addr flush dev wwan0
ip addr add <ip>/<prefix> dev wwan0
ip route replace default via <gateway> dev wwan0
```

If MTU is available, it is applied to the interface.

DNS returned by QMI is applied to `systemd-resolved` through `resolvectl`, with
`systemd-resolve` as a compatibility fallback.

## Removed Old QMI Behavior

QMI no longer uses the old recovery flow:

- No `/usr/bin/qmi-dial.sh`
- No third-failure `AT+CGATT=1`
- No hard-coded sixth-failure reset

QMI now uses the same continuous network fault count, 20-second interval
backoff, and `cfun_reset_after=15` reset threshold as ECM.
