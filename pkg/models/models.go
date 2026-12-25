package models

import (
    "strings"
    "time"
)

type NodeInfo struct {
    ID           string   `json:"id,omitempty"`
    Hostname     string   `json:"hostname"`
    VPNIP        string   `json:"vpn_ip"`
    OS           string   `json:"os"`
    Architecture string   `json:"architecture"`
    CPU          int      `json:"cpu"`
    MemoryTotal  int64    `json:"memory_total"`
    DiskTotal    int64    `json:"disk_total"`
    Capabilities []string `json:"capabilities"`
    Version string `json:"version"`
}

type Heartbeat struct {
    ID           uint      `gorm:"primaryKey" json:"-"`
    CPUPercent   float64   `json:"cpu_percent"`
    MemoryUsed   int64     `json:"memory_used"`
    MemoryTotal  int64     `json:"memory_total"`
    DiskUsed     int64     `json:"disk_used"`
    DiskTotal    int64     `json:"disk_total"`
    LoadAvg1     float64   `json:"load_avg_1"`
    LoadAvg5     float64   `json:"load_avg_5"`
    LoadAvg15    float64   `json:"load_avg_15"`
    PingLatency  float64   `json:"ping_latency"`
    WiFiSignal   int       `json:"wifi_signal"`
    Uptime       int64     `json:"uptime"`
    Timestamp    time.Time `json:"timestamp"`
    AgentVersion string      `json:"agent_version"`
    Containers   []Container `json:"containers"`
    Architecture string      `json:"architecture,omitempty"`
    // Resources is the swap, memory/disk pressure and biggest programs on this machine (Linux only).
    Resources *NodeResources `json:"resources,omitempty"`
}

// ProcessUse is what one program (all processes with the same name) holds on this machine.
type ProcessUse struct {
    Name  string `json:"name"`
    Count int    `json:"count"`
    RSS   int64  `json:"rss"`  // resident memory in bytes
    Swap  int64  `json:"swap"` // bytes pushed out to swap
}

// NodeResources is what a plain CPU/memory/disk reading does not show: swap, how long tasks wait for memory and
// disk (Linux pressure stall information; -1 when the kernel does not report it), and the biggest programs.
type NodeResources struct {
    SwapTotal   int64        `json:"swap_total"`
    SwapUsed    int64        `json:"swap_used"`
    MemPressure float64      `json:"mem_pressure"`
    IOPressure  float64      `json:"io_pressure"`
    TopProcs    []ProcessUse `json:"top_procs"`
}

// Container is one container on this node, as reported to the Hub.
type Container struct {
    Name      string `json:"name"`
    Image     string `json:"image"`
    State     string `json:"state"`  // running, exited, restarting, ...
    Status    string `json:"status"` // Docker's text, e.g. "Up 3 hours"
    Ports     string `json:"ports"`
    Managed   bool   `json:"managed"` // started by the Hub
    ProjectID string `json:"project_id,omitempty"`
}

// HeartbeatReply is what the Hub answers to a heartbeat.
type HeartbeatReply struct {
    Status      string `json:"status"`
    Maintenance bool   `json:"maintenance"`
    // WireGuardEndpoint is the Hub's current WG_ENDPOINT (host:port); the
    // agent moves its tunnel there if it changed. Empty from older Hubs.
    WireGuardEndpoint string `json:"wireguard_endpoint,omitempty"`
}

// MaintenanceResult is the Hub's answer to a maintenance change.
type MaintenanceResult struct {
    Moving []string `json:"moving"`
    Stays  []string `json:"stays"`
    Error  string   `json:"error"`
}

type EnvVar struct {
    Key   string `json:"key"`
    Value string `json:"value"`
}

type JobPayload struct {
    Image         string    `json:"image"`
    ContainerName string    `json:"container_name"`
    SourceNodeIP  string    `json:"source_node_ip"`
    Repository    string    `json:"repository"`
    Branch        string    `json:"branch"`
    BuildCommand  string    `json:"build_command"`
    StartCommand  string    `json:"start_command"`
    InstallCmd    string    `json:"install_cmd"`
    LastDeployed  time.Time `json:"last_deployed"`
    Ports         []string  `json:"ports"`
    Volumes       []string  `json:"volumes"`
    EnvVars       []EnvVar  `json:"env_vars"`
    Operation     string    `json:"operation"`
    MigrationID   string    `json:"migration_id"`
    // AllowEmulation lets an image of another CPU architecture run here under QEMU.
    AllowEmulation bool `json:"allow_emulation"`
}

type Job struct {
    ID          string    `json:"id"`
    Type        string    `json:"type"`
    Status      string    `json:"status"`
    Command     string    `json:"command"`
    WorkingDir  string    `json:"working_dir"`
    Environment []string  `json:"environment"`
    Timeout     int       `json:"timeout"`
    CreatedAt   time.Time `json:"created_at"`
    Payload *JobPayload `json:"payload,omitempty"`
}

type JobResult struct {
    JobID    string `json:"job_id"`
    Status   string `json:"status"`
    Logs     string `json:"logs"`
    ExitCode int    `json:"exit_code"`
    Duration int64  `json:"duration"`
    // ErrorCode names why a job failed when the Hub should act on it, e.g. "arch_mismatch".
    ErrorCode string `json:"error_code,omitempty"`
    // ImageArch is the pulled image's architecture ("amd64", "arm64"); ImagePlatforms the
    // linux platforms the registry has for it ("linux/amd64"). Set by deploy jobs.
    ImageArch      string   `json:"image_arch,omitempty"`
    ImagePlatforms []string `json:"image_platforms,omitempty"`
}


// ImageRef returns image with ":latest" added only when it has no tag or
// digest. The hub stores images from CI with their tag already attached
// ("ghcr.io/o/app:<sha>"); a registry host's port ("host:5000/app") is not a tag.
func ImageRef(image string) string {
    if strings.Contains(image, "@") {
        return image
    }
    lastSlash := strings.LastIndex(image, "/")
    if strings.Contains(image[lastSlash+1:], ":") {
        return image
    }
    return image + ":latest"
}
