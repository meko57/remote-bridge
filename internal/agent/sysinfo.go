package agent

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"vdsbridge/internal/proto"
)

var (
	modKernel32      = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemory = modKernel32.NewProc("GlobalMemoryStatusEx")
	procTick64       = modKernel32.NewProc("GetTickCount64")
)

type memoryStatusEx struct {
	Length                                             uint32
	MemoryLoad                                         uint32
	TotalPhys, AvailPhys, TotalPageFile, AvailPageFile uint64
	TotalVirtual, AvailVirtual, AvailExtendedVirtual   uint64
}

// CollectInfo gathers static-ish facts about the machine.
func CollectInfo() proto.Info {
	info := proto.Info{Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Agent: proto.Version,
		Time: time.Now().Format(time.RFC3339)}
	info.Hostname, _ = os.Hostname()
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE); err == nil {
		defer k.Close()
		info.OS, _, _ = k.GetStringValue("ProductName")
		if dv, _, err := k.GetStringValue("DisplayVersion"); err == nil && dv != "" {
			info.OS += " " + dv
		}
		build, _, _ := k.GetStringValue("CurrentBuild")
		if ubr, _, err := k.GetIntegerValue("UBR"); err == nil {
			build = fmt.Sprintf("%s.%d", build, ubr)
		}
		info.Build = build
	}
	ms := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := procGlobalMemory.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		info.MemTotal, info.MemFree = ms.TotalPhys, ms.AvailPhys
	}
	if r, _, _ := procTick64.Call(); r != 0 {
		info.UptimeSec = uint64(r) / 1000
	}
	mask, _ := windows.GetLogicalDrives()
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := fmt.Sprintf("%c:\\", 'A'+i)
		p, _ := windows.UTF16PtrFromString(root)
		if t := windows.GetDriveType(p); t != windows.DRIVE_FIXED && t != windows.DRIVE_REMOVABLE {
			continue
		}
		var free, total, totalFree uint64
		if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err == nil && total > 0 {
			info.Disks = append(info.Disks, proto.DiskInfo{Drive: root, Total: total, Free: free})
		}
	}
	info.IPs = LocalIPs()
	return info
}

// LocalIPs lists non-loopback, non-link-local IPv4 addresses.
func LocalIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() {
			continue
		}
		if v4 := ipn.IP.To4(); v4 != nil {
			out = append(out, v4.String())
		}
	}
	return out
}
