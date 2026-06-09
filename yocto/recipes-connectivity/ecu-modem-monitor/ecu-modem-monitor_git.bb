SUMMARY = "ECU Modem Monitor Service (Prebuilt from GitHub)"
DESCRIPTION = "Installs the prebuilt ARMv7 ECU modem monitor for QMI and ECM recovery."
LICENSE = "CLOSED"

# The GitHub SSH key must be configured on the Yocto build host.
SRC_URI = "git://git@github.com/peakforever/ecu-modem-monitor.git;protocol=ssh;branch=master \
           file://ecu-modem-monitor.service \
           file://mobile-wan.json"

# Development setting. Pin SRCREV to a reviewed commit for production images.
SRCREV = "${AUTOREV}"

S = "${WORKDIR}/git"

inherit systemd

# The repository contains an ARMv7 binary built for the i.MX6UL.
PACKAGE_ARCH = "${MACHINE_ARCH}"
COMPATIBLE_HOST = "arm.*-linux"

do_configure[noexec] = "1"
do_compile[noexec] = "1"

do_install() {
    if [ ! -f "${S}/bin/ecu-modem-monitor" ]; then
        bbfatal "Prebuilt binary not found: ${S}/bin/ecu-modem-monitor"
    fi

    install -d ${D}${bindir}
    install -m 0755 ${S}/bin/ecu-modem-monitor \
        ${D}${bindir}/ecu-modem-monitor

    install -d ${D}${systemd_system_unitdir}
    install -m 0644 ${WORKDIR}/ecu-modem-monitor.service \
        ${D}${systemd_system_unitdir}/ecu-modem-monitor.service

    install -d ${D}${sysconfdir}/ecu
    install -m 0644 ${WORKDIR}/mobile-wan.json \
        ${D}${sysconfdir}/ecu/mobile-wan.json
}

SYSTEMD_SERVICE_${PN} = "ecu-modem-monitor.service"
SYSTEMD_AUTO_ENABLE_${PN} = "enable"

RDEPENDS_${PN} += "\
    libqmi \
    iproute2 \
    iputils-ping \
    busybox-udhcpc \
"

CONFFILES_${PN} += "${sysconfdir}/ecu/mobile-wan.json"

# The Go binary is stripped before it is committed to the source repository.
INSANE_SKIP_${PN} += "already-stripped ldflags"

FILES_${PN} += "\
    ${bindir}/ecu-modem-monitor \
    ${systemd_system_unitdir}/ecu-modem-monitor.service \
    ${sysconfdir}/ecu/mobile-wan.json \
"
