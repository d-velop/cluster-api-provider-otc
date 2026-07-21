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

// Package metrics defines OTC-specific Prometheus collectors and exposes them on
// the controller-runtime metrics endpoint. All observations are best-effort and
// must never alter caller control flow.
package metrics

import (
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	// apiRequestDuration records latency of each OTC API HTTP attempt. Its _count
	// series doubles as the request/error count (sum over status_class 4xx/5xx/error).
	apiRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "otc_api_request_duration_seconds",
			Help:    "Latency of OTC API HTTP requests, by method, service, and status class.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"method", "service", "status_class"},
	)

	// ecsJobDuration records wall-clock latency of asynchronous OTC ECS jobs.
	ecsJobDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "otc_ecs_job_duration_seconds",
			Help:    "Wall-clock latency of asynchronous OTC ECS jobs, by operation and result.",
			Buckets: []float64{1, 5, 15, 30, 60, 120, 300},
		},
		[]string{"operation", "result"},
	)

	// orphanedResources counts OTC resources deliberately leaked by
	// best-effort teardown steps (the log-and-continue policy that keeps the
	// cluster finalizer from blocking forever on OTC platform bugs). Each
	// increment is a resource an operator must clean up manually in OTC —
	// alert on it.
	orphanedResources = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "otc_orphaned_resources_total",
			Help: "OTC resources leaked by best-effort cluster teardown, by resource type. Non-zero means manual cleanup.",
		},
		[]string{"resource"},
	)

	registerOnce sync.Once
)

// Register adds the OTC collectors to controller-runtime's global registry.
// Idempotent: safe to call more than once.
func Register() {
	registerOnce.Do(func() {
		ctrlmetrics.Registry.MustRegister(apiRequestDuration, ecsJobDuration, orphanedResources)
	})
}

// RecordOrphanedResource counts one OTC resource leaked by a best-effort
// teardown step. resource is a stable type label (e.g. "eip", "nat-gateway"),
// never an ID (IDs are unbounded and belong in the log/event, not a label).
func RecordOrphanedResource(resource string) {
	orphanedResources.WithLabelValues(resource).Inc()
}

// serviceFromHost returns the first DNS label of host (e.g. "ecs" for
// "ecs.eu-de.otc.t-systems.com"), or "unknown" if host is empty.
func serviceFromHost(host string) string {
	if host == "" {
		return "unknown"
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		return host[:i]
	}
	return host
}

// statusClass buckets an HTTP status code into 2xx..5xx, or "unknown" below 200.
func statusClass(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code >= 400 && code < 500:
		return "4xx"
	case code >= 500:
		return "5xx"
	default:
		return "unknown"
	}
}

// ObserveAPIRequest records the latency of one completed OTC API attempt.
func ObserveAPIRequest(method, host string, statusCode int, d time.Duration) {
	apiRequestDuration.WithLabelValues(method, serviceFromHost(host), statusClass(statusCode)).Observe(d.Seconds())
}

// ObserveAPIError records an OTC API attempt that produced no response
// (connection-level failure); status_class is "error".
func ObserveAPIError(method, host string, d time.Duration) {
	apiRequestDuration.WithLabelValues(method, serviceFromHost(host), "error").Observe(d.Seconds())
}

// ObserveJob records the latency of an asynchronous OTC ECS job.
// operation is "create" or "delete"; result is "success" or "failed".
func ObserveJob(operation, result string, d time.Duration) {
	ecsJobDuration.WithLabelValues(operation, result).Observe(d.Seconds())
}
