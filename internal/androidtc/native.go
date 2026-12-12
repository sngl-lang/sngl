package androidtc

import "fmt"

// The native builds of the JVM tools in an Android build, published by
// github.com/sngl-lang/android-tools: kotlinc (with the compose and
// kotlinx.serialization plugins compiled in) and d8, each a GraalVM native
// image, so the gradle-free build needs no JDK. One release holds every tool
// for every host; its SHA256SUMS is copied into nativeSums, and an asset not
// listed there is not used.

// NativeRelease is the android-tools release sngl downloads from.
const NativeRelease = "v3"

// nativeBase is where NativeRelease's assets are downloaded from; a test
// points it at a local server.
var nativeBase = "https://github.com/sngl-lang/android-tools/releases/download/" + NativeRelease + "/"

// nativeSums is NativeRelease's SHA256SUMS.
var nativeSums = map[string]string{
	"d8-8.7.18-darwin-amd64-v1.tar.gz":     "041bb3f5f62b0bf7bab32d77f8d208dd0f92b34fa27e2362ee8cd293afc34340",
	"d8-8.7.18-darwin-amd64.tar.gz":        "1fee8e8797751af1b6909174dd5a2bf2cb6ab5d877e7ea4352d973587d6da3b3",
	"d8-8.7.18-darwin-arm64.tar.gz":        "61b7495e51898a701f7473b6a417ca7f097e24524ff7c8f04c930f3f0ffc6da7",
	"d8-8.7.18-linux-amd64-v1.tar.gz":      "3edb0c941b749620f6a68160e3cdef291486574b6cce6ec8142fa93d1a5c8e48",
	"d8-8.7.18-linux-amd64.tar.gz":         "fc034eeace67b689e3400e2506971717b63fbe5cd52e1bbad6cf10198c4ad1a2",
	"d8-8.7.18-linux-arm64.tar.gz":         "155091d9f9103268bd5842483b0b96caf1c621fa67d3adf05f3f32d4d5a4351d",
	"d8-8.7.18-windows-amd64-v1.zip":       "2767cf6986f25fbe2a0afead155fb1c2f959b52691250702462caf3b8e563f59",
	"d8-8.7.18-windows-amd64.zip":          "5d8ea9f8b1a5f3d553ef157adaa6094088f83caf7239cccb43a370b4a9285e73",
	"kotlinc-2.1.0-darwin-amd64-v1.tar.gz": "b79512b0e256302e2a31f70c174465ec942e4f0cb5b22fb62ff49b705aa4a4f9",
	"kotlinc-2.1.0-darwin-amd64.tar.gz":    "f8e07c1a23e9ae2b7b3c3f420be3e7b2244e8fbd86b6f9bab0be0ea07a08deeb",
	"kotlinc-2.1.0-darwin-arm64.tar.gz":    "7f52a9eb707678c37e5de67759428bc8ccdec94755e35051bfca955e81de846c",
	"kotlinc-2.1.0-linux-amd64-v1.tar.gz":  "7960e799a4cd81c56e6838ab8b4d341eb66b6ccae88c33bab7f0180819f92cde",
	"kotlinc-2.1.0-linux-amd64.tar.gz":     "05bdfa9aeb74795c5a7e555a79d062178061cd5fec0d5a248e910c419e0fcb00",
	"kotlinc-2.1.0-linux-arm64.tar.gz":     "e799f9b24384e794546fd80eee599a66d82eafbc3deeb9c78f5d8bc162322f63",
	"kotlinc-2.1.0-windows-amd64-v1.zip":   "efd1e2c6c033b9cce5e28637557180739f59e7b96782c60ac4f3097a1986057e",
	"kotlinc-2.1.0-windows-amd64.zip":      "7ac440631541b8c950224ffa99ced979ee9a402d260d4b1c47ccafae83838859",
}

// NativeArch is the arch a host's release asset is named for. native-image
// builds amd64 for x86-64-v3 (AVX2, BMI2, FMA) unless told, and a CPU
// without it refuses that image at startup, so the release builds each
// amd64 tool for x86-64-v1 too, as `amd64-v1`. x86v3 is whether this CPU
// has what x86-64-v3 needs; other archs have one build.
func NativeArch(goarch string, x86v3 bool) string {
	if goarch == "amd64" && !x86v3 {
		return "amd64-v1"
	}
	return goarch
}

// NativeAsset is the release asset of tool ("kotlinc" or "d8") at version for
// a host, its URL and SHA-256, or ok false where none is published. arch is
// NativeArch's.
func NativeAsset(tool, version, goos, arch string) (url, sha256 string, ok bool) {
	if version == "" {
		return "", "", false
	}
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	name := fmt.Sprintf("%s-%s-%s-%s%s", tool, version, goos, arch, ext)
	sum, ok := nativeSums[name]
	if !ok {
		return "", "", false
	}
	return nativeBase + name, sum, true
}
