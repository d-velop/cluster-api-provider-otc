/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package compute

import (
	"fmt"
	"time"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/metrics"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
)

// Async ECS job polling (create and delete). The machine controller submits
// jobs non-blocking and polls them here on later reconciles.

// Job phases, normalized from cloudservers.JobStatus.Status. Shared by create
// and delete jobs (OTC uses one job API for both).
const (
	JobRunning = "RUNNING"
	JobSuccess = "SUCCESS"
	JobFailed  = "FAIL"
)

// JobResult is the non-blocking view of an in-flight ECS job.
type JobResult struct {
	Phase      string // JobRunning | JobSuccess | JobFailed
	ServerID   string // create jobs only: set when Phase == JobSuccess
	FailReason string // set when Phase == JobFailed
}

// GetCreateJob fetches the current status of an ECS create job WITHOUT
// blocking. Replicates the SDK's unexported jobURL: <endpoint>/jobs/<jobID>.
func GetCreateJob(client *cloud.Client, jobID string) (JobResult, error) {
	js, err := getJobStatus(client, jobID)
	if err != nil {
		return JobResult{}, fmt.Errorf("failed to get create job %s: %w", jobID, err)
	}
	res := interpretJob(js, true)
	observeJob("create", js, res.Phase)
	return res, nil
}

// GetDeleteJob fetches the current status of an ECS delete job WITHOUT
// blocking. Unlike create jobs, SUCCESS carries no server_id — completion is
// completion.
func GetDeleteJob(client *cloud.Client, jobID string) (JobResult, error) {
	js, err := getJobStatus(client, jobID)
	if err != nil {
		return JobResult{}, fmt.Errorf("failed to get delete job %s: %w", jobID, err)
	}
	res := interpretJob(js, false)
	observeJob("delete", js, res.Phase)
	return res, nil
}

func getJobStatus(client *cloud.Client, jobID string) (*cloudservers.JobStatus, error) {
	if client == nil {
		return nil, fmt.Errorf("OTC client not initialized")
	}
	c := client.ComputeV1
	var js cloudservers.JobStatus
	if _, err := c.Get(c.ServiceURL("jobs", jobID), &js, nil); err != nil {
		return nil, err
	}
	return &js, nil
}

// interpretJob normalizes an OTC job status into a JobResult. wantServerID
// selects the SUCCESS contract: create jobs must carry server_id in SubJobs —
// a "SUCCESS" whose SubJobs/server_id is not yet populated is reported as
// still RUNNING rather than succeeding without an ID (guards an empty slice);
// delete jobs succeed bare.
func interpretJob(js *cloudservers.JobStatus, wantServerID bool) JobResult {
	switch js.Status {
	case JobSuccess:
		if !wantServerID {
			return JobResult{Phase: JobSuccess}
		}
		if len(js.Entities.SubJobs) > 0 {
			if id := js.Entities.SubJobs[0].Entities["server_id"]; id != "" {
				return JobResult{Phase: JobSuccess, ServerID: id}
			}
		}
		return JobResult{Phase: JobRunning}
	case JobFailed:
		reason := js.FailReason
		if reason == "" {
			reason = js.ErrorCode
		}
		return JobResult{Phase: JobFailed, FailReason: reason}
	default: // RUNNING, INIT, "", or anything unexpected → keep polling
		return JobResult{Phase: JobRunning}
	}
}

// observeJob records the job-duration metric once the job reaches a terminal
// phase; non-terminal phases record nothing.
func observeJob(kind string, js *cloudservers.JobStatus, phase string) {
	var outcome string
	switch phase {
	case JobSuccess:
		outcome = "success"
	case JobFailed:
		outcome = "failed"
	default:
		return
	}
	if d, ok := jobDuration(js.BeginTime, js.EndTime); ok {
		metrics.ObserveJob(kind, outcome, d)
	}
}

// jobLayouts are the timestamp formats OTC ECS jobs use for begin_time/end_time.
var jobLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05.000Z",
	"2006-01-02T15:04:05",
}

// jobDuration parses OTC job begin/end timestamps and returns end-begin.
// Best-effort: returns ok=false if either is empty, unparseable, or end<begin.
func jobDuration(begin, end string) (time.Duration, bool) {
	b, okB := parseJobTime(begin)
	e, okE := parseJobTime(end)
	if !okB || !okE {
		return 0, false
	}
	d := e.Sub(b)
	if d < 0 {
		return 0, false
	}
	return d, true
}

func parseJobTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, l := range jobLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
