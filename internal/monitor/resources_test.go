package monitor

import (
	"runtime"
	"testing"
)

func TestResourceParsers(t *testing.T) {
	total, avail, st, sf := parseMeminfo("MemTotal:  1000 kB\nMemAvailable: 400 kB\nSwapTotal: 200 kB\nSwapFree: 50 kB\n")
	if total != 1000*1024 || avail != 400*1024 || st != 200*1024 || sf != 50*1024 {
		t.Errorf("meminfo: %d %d %d %d", total, avail, st, sf)
	}
	psi := "some avg10=20.60 avg60=1 avg300=1 total=1\nfull avg10=16.91 avg60=1 avg300=1 total=2\n"
	if parsePSI(psi, "some") != 20.60 || parsePSI(psi, "full") != 16.91 || parsePSI("", "some") != -1 {
		t.Error("psi")
	}
	if statusKB("Name:\tx\nVmRSS:\t  2048 kB\n", "VmRSS") != 2048*1024 {
		t.Error("statusKB")
	}
	if r := collectResources(); runtime.GOOS == "linux" && (r == nil || len(r.TopProcs) == 0) {
		t.Errorf("collectResources on this machine: %+v", r)
	}
}
