package monitor

import (
	"bufio"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/asdl/agent/pkg/models"
)

// collectResources reads swap, pressure and the biggest programs from /proc. Nil off Linux. Anything the
// kernel does not provide stays zero (pressure: -1), so a missing file only means a thinner report.
func collectResources() *models.NodeResources {
	if runtime.GOOS != "linux" {
		return nil
	}
	_, _, swapTotal, swapFree := parseMeminfo(readProc("/proc/meminfo"))
	return &models.NodeResources{
		SwapTotal:   swapTotal,
		SwapUsed:    swapTotal - swapFree,
		MemPressure: parsePSI(readProc("/proc/pressure/memory"), "some"),
		IOPressure:  parsePSI(readProc("/proc/pressure/io"), "full"),
		TopProcs:    topProcesses("/proc", 5),
	}
}

func readProc(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// parseMeminfo returns total, available, swap total and swap free, in bytes, from /proc/meminfo text.
func parseMeminfo(text string) (total, avail, swapTotal, swapFree int64) {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		kb, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = kb * 1024
		case "MemAvailable:":
			avail = kb * 1024
		case "SwapTotal:":
			swapTotal = kb * 1024
		case "SwapFree:":
			swapFree = kb * 1024
		}
	}
	return
}

// parsePSI returns the avg10 value of the "some" or "full" line of a /proc/pressure file, or -1.
func parsePSI(text, kind string) float64 {
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != kind {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg10="); ok {
				if x, err := strconv.ParseFloat(v, 64); err == nil {
					return x
				}
			}
		}
	}
	return -1
}

// statusKB reads one "Key:   123 kB" value, in bytes, from a /proc/<pid>/status text.
func statusKB(text, key string) int64 {
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				kb, _ := strconv.ParseInt(f[0], 10, 64)
				return kb * 1024
			}
		}
	}
	return 0
}

// topProcesses groups processes by name and returns the n using the most memory (resident plus swapped out).
func topProcesses(procDir string, n int) []models.ProcessUse {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return nil
	}
	byName := map[string]*models.ProcessUse{}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(procDir + "/" + e.Name() + "/status")
		if err != nil {
			continue
		}
		text := string(b)
		name := ""
		if rest, ok := strings.CutPrefix(strings.SplitN(text, "\n", 2)[0], "Name:"); ok {
			name = strings.TrimSpace(rest)
		}
		// RssAnon is the process's own (anonymous) resident memory. VmRSS also counts file-backed and shared pages,
		// which every process of a program (a browser has dozens) counts again, so its sum overshoots real use.
		rss, swap := statusKB(text, "RssAnon"), statusKB(text, "VmSwap")
		if rss == 0 {
			rss = statusKB(text, "VmRSS") // kernels before 4.5 have no RssAnon
		}
		if name == "" || (rss == 0 && swap == 0) {
			continue
		}
		u := byName[name]
		if u == nil {
			u = &models.ProcessUse{Name: name}
			byName[name] = u
		}
		u.Count++
		u.RSS += rss
		u.Swap += swap
	}
	out := make([]models.ProcessUse, 0, len(byName))
	for _, u := range byName {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RSS+out[i].Swap > out[j].RSS+out[j].Swap })
	if len(out) > n {
		out = out[:n]
	}
	return out
}
