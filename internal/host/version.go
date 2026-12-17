package host

import "runtime/debug"

// version is set at build time with -ldflags "-X github.com/wangzw/devflow/internal/host.version=<version>".
var version string

type buildInfoValue struct {
	ModuleVersion string
	Revision      string
}

var readBuildInfo = func() (buildInfoValue, bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return buildInfoValue{}, false
	}
	out := buildInfoValue{ModuleVersion: info.Main.Version}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			out.Revision = setting.Value
			break
		}
	}
	return out, true
}

func versionString() string {
	if version != "" {
		return version
	}
	info, ok := readBuildInfo()
	if ok {
		if info.ModuleVersion != "" && info.ModuleVersion != "(devel)" {
			return info.ModuleVersion
		}
		if info.Revision != "" {
			return info.Revision
		}
	}
	return "dev"
}
