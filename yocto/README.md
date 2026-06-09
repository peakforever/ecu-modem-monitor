# Yocto Zeus integration

Copy `recipes-connectivity/ecu-modem-monitor` into the corresponding directory
of your custom Yocto layer.

Add the package to the image:

```bitbake
IMAGE_INSTALL_append = " ecu-modem-monitor"
```

The recipe does not compile Go source. It installs the prebuilt i.MX6UL ARMv7
binary from:

```text
bin/ecu-modem-monitor
```

Run `make build` and push the generated binary before starting BitBake. The
recipe uses `${AUTOREV}` for development. Replace it with a fixed commit hash
for production images.

The build host needs GitHub SSH access because `SRC_URI` uses `protocol=ssh`.
The image also needs the Zeus `meta-oe` layer for `libqmi`.
