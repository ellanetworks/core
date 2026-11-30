// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package keymanager

import "github.com/prometheus/client_golang/prometheus"

func RegisterMetrics(m *Manager) {
	locked := prometheus.NewDesc(
		"app_encryption_node_locked",
		"1 when this node cannot unlock the encryption keys.",
		nil,
		nil,
	)

	available := prometheus.NewDesc(
		"app_encryption_key_available",
		"1 when this node can use its configured encryption key, checked every minute.",
		nil,
		nil,
	)

	remaining := prometheus.NewDesc(
		"app_encryption_migration_rows_remaining",
		"Stored secrets left to re-encrypt under the active data key, or to encrypt during the upgrade to encryption at rest. Leader only.",
		nil,
		nil,
	)

	failures := prometheus.NewDesc(
		"app_encryption_verification_failures",
		"Stored secrets that were not encrypted or did not decrypt at the last verification of the upgrade to encryption at rest. Leader only.",
		nil,
		nil,
	)

	prometheus.MustRegister(prometheus.CollectorFunc(func(ch chan<- prometheus.Metric) {
		ch <- prometheus.MustNewConstMetric(locked, prometheus.GaugeValue, gauge(m.Status().Locked))

		ch <- prometheus.MustNewConstMetric(available, prometheus.GaugeValue, gauge(m.available.Load()))

		ch <- prometheus.MustNewConstMetric(remaining, prometheus.GaugeValue, float64(m.remaining.Load()))

		ch <- prometheus.MustNewConstMetric(failures, prometheus.GaugeValue, float64(m.migration.failures.Load()))
	}))
}

func gauge(b bool) float64 {
	if b {
		return 1
	}

	return 0
}
