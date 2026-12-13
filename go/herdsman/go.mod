module github.com/dorokuma/pi-extensions/go/herdsman

go 1.26.0

// Pig resolves this requirement to the version-matched staged SDK at build time.
// No `replace`: a local path here would hijack Pig's staged SDK injection.
require github.com/Pi-in-Go/PiG/extensions/sdk v0.0.0
