package model

import "time"

// Capacity is how close the components of Argo CD are to their limits.
type Capacity struct {
	Controllers []ControllerLoad
	RepoServers []RepoServerLoad
	Components  []Component
}

// ControllerLoad is the load of one application controller pod.
type ControllerLoad struct {
	Pod        string
	Reconcile  QueueLoad // compares Applications
	Operations QueueLoad // syncs Applications
	CPU        CPU
}

// QueueLoad describes a queue and the processors that take work from it.
type QueueLoad struct {
	Processors int     // configured
	Busy       float64 // processors working, on average
	Wait       float64 // seconds that an item waited, on average
	PerMinute  float64 // items taken
}

// CPU is the use of the main process, in cores. Helm and other child processes
// are not included. Limit is 0 when there is none.
type CPU struct {
	Used  float64
	Limit float64
}

// RepoServerLoad is the load of one repo-server pod.
type RepoServerLoad struct {
	Pod         string
	Pending     float64 // manifest and Git requests in progress or waiting
	Parallelism int     // reposerver.parallelism.limit, 0 means no limit
	LimitWait   float64 // seconds that a request waited for that limit, on average; from v3.5
	CPU         CPU
}

// Component is one part of Argo CD.
type Component struct {
	Name     string // value of app.kubernetes.io/name
	Pods     int    // running pods
	Restarts []Restart
}

// Restart is the last time that a container of a pod stopped.
type Restart struct {
	Pod    string
	Reason string // such as OOMKilled or Error
	At     time.Time
	Count  int // restarts since the pod was created
}
