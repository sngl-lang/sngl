package androidtc

import "fmt"

// The native builds of the JVM tools in an Android build, published by
// github.com/sngl-lang/android-tools: kotlinc (with the compose and
// kotlinx.serialization plugins compiled in) and d8, each a GraalVM native
// image, so the gradle-free build needs no JDK. One release holds every tool
// for every host; its SHA256SUMS is copied into nativeSums, and an asset not
// listed there is not used.

// NativeRelease is the android-tools release sngl downloads from.
const NativeRelease = "v2"

// nativeBase is where NativeRelease's assets are downloaded from; a test
// points it at a local server.
var nativeBase = "https://github.com/sngl-lang/android-tools/releases/download/" + NativeRelease + "/"

// nativeSums is NativeRelease's SHA256SUMS.
var nativeSums = map[string]string{
	"d8-8.7.18-darwin-amd64-v1.tar.gz":     "8891342644f620eb3eace5334259e2412ad1f20f3f836c57db407ce0a788aa49",
	"d8-8.7.18-darwin-amd64.tar.gz":        "3dab885d5d7c4259a41ee4a542db96d4529514c18a993ab9ae5ec93ac6c69086",
	"d8-8.7.18-darwin-arm64.tar.gz":        "f6cb8a70f36a58c2089dd22256c09cab0e95b6d518b54e5cd248f3fe6e13c48c",
	"d8-8.7.18-linux-amd64-v1.tar.gz":      "e56ed378d06bd410e7473b916bc4e667b809fa488136c08fddbe00072aeeb892",
	"d8-8.7.18-linux-amd64.tar.gz":         "e4f01afba53c41a55819cc3ab6c0bcf0b10a625f60eca6d7f2b43db8cc62f076",
	"d8-8.7.18-linux-arm64.tar.gz":         "f04144006bf71ae4cc22297d18b5da9a54b8eaa3ea1286e46a32718b18887e54",
	"d8-8.7.18-windows-amd64-v1.zip":       "2cc64e063e01384c3f11379de4d417ec39d69621b428ef1e5b42046183837c74",
	"d8-8.7.18-windows-amd64.zip":          "7d98ffada04d3f475b5d997e444ae9784b2d25f927c238ed4dc6b23d87b5c97b",
	"kotlinc-2.1.0-darwin-amd64-v1.tar.gz": "e3f501676df0184d54dfab75d38ad9ba2272189fe58909d9652cddc80f869226",
	"kotlinc-2.1.0-darwin-amd64.tar.gz":    "0bdf77c46735001a38876a40da76f8434697dcec700939daab4c68350ea0101d",
	"kotlinc-2.1.0-darwin-arm64.tar.gz":    "0adbb78f9a8804abee59a59fecf9ecb8f83378034b48caaf1746bd719635403c",
	"kotlinc-2.1.0-linux-amd64-v1.tar.gz":  "82fd3973a5f9f3d8af17d5c8dd8279d531a5c98d55e76089bcd75f935425443c",
	"kotlinc-2.1.0-linux-amd64.tar.gz":     "a74898c754de2b32109c8559d04159a7832e78a54a0a56dbc649460975b16b16",
	"kotlinc-2.1.0-linux-arm64.tar.gz":     "674d0782c032a3fe6dda5ab259814b32d25ab02ebb5deb5fc431014b57097fcb",
	"kotlinc-2.1.0-windows-amd64-v1.zip":   "ef02fa15a8d4538af2ef863a41bf9e25974791ab0227eb8edb676313bcc51d54",
	"kotlinc-2.1.0-windows-amd64.zip":      "f3eb14b9c0055b98bfc2a59f679d8d7e7d70429eb4cdfed8d1530bfd1a83969c",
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
