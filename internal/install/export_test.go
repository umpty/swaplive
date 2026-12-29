package install

import (
	"context"
	"os"
)

func SocketUnitText(o *Options) string { return socketUnit(o) }

func ServiceUnitText(o *Options) string { return serviceUnit(o) }

func WriteOneUnit(dir, name, content string) (bool, error) { return writeUnit(dir, name, content) }

func WriteBothUnits(o *Options) (bool, error) { return writeUnits(o) }

func AddKeysFor(o *Options, uid, gid int) error { return addKeys(o, account{uid, gid}) }

func ClaimRootFor(o *Options) error { return claimRoot(o) }

func PlaceProgramFor(o *Options) error { return placeProgram(o) }

func SaveConfigFor(o *Options) error { return saveConfig(o) }

func LayoutFor(o *Options) error { return layout(o, account{os.Getuid(), os.Getgid()}) }

func CheckPortsFor(o *Options, held []string, holder func(string) string) error {
	return checkPorts(o, held, holder)
}

func HolderOf(output string) string { return holderIn(output) }

func PreCheckFor(o *Options) error { return preCheck(o) }

func ExecuteFor(name string, args ...string) error {
	return execute(context.Background(), name, args...)
}

func HostnameOf() string { return hostname() }

func PortHolderOf(addr string) string { return portHolder(addr) }

func CanHandOverNow() bool { return canHandOver(context.Background()) }

func ActiveSocketNow() bool { return activeSocket(context.Background()) }

func KeepData(from, to string) error { return keep(from, to) }
