// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
)

func stormWrites(ues, perUE, early int, attribute bool, base int64) []dbwriter.RadioEventWrite {
	var out []dbwriter.RadioEventWrite

	ts := base

	for step := 0; step < perUE; step++ {
		for u := 0; u < ues; u++ {
			ts++
			ran := int64(u)
			imsi := ""

			if step >= early {
				imsi = fmt.Sprintf("00101%010d", u)
			}

			if step == early && attribute {
				out = append(out, dbwriter.RadioEventWrite{Attribution: &dbwriter.RadioEventAttribution{RadioRef: fmt.Sprintf("gnb-%d", u%16), RanUeID: ran, Since: base + int64(u) + 1, IMSI: imsi}})
			}

			out = append(out, dbwriter.RadioEventWrite{Event: &dbwriter.RadioEvent{Timestamp: ts, Protocol: "NGAP", MessageType: "UplinkNASTransport", Direction: "inbound", RadioRef: fmt.Sprintf("gnb-%d", u%16), RanUeID: &ran, IMSI: imsi, Raw: make([]byte, 120)}})
		}
	}

	return out
}

func BenchmarkStormWrites(b *testing.B) {
	for _, ues := range []int{100, 1000, 5000} {
		for _, attribute := range []bool{false, true} {
			b.Run(fmt.Sprintf("ues=%d/backfill=%v", ues, attribute), func(b *testing.B) {
				ctx := context.Background()

				d, err := db.NewDatabaseWithoutRaft(ctx, filepath.Join(b.TempDir(), "db.sqlite3"))
				if err != nil {
					b.Fatal(err)
				}

				defer func() { _ = d.Close() }()

				pre := stormWrites(5000, 20, 20, false, 0)
				for i := 0; i < len(pre); i += 256 {
					if err := d.WriteRadioEvents(ctx, pre[i:min(i+256, len(pre))]); err != nil {
						b.Fatal(err)
					}
				}

				events := 0

				b.ResetTimer()

				for n := 0; n < b.N; n++ {
					writes := stormWrites(ues, 20, 4, attribute, int64(1_000_000*(n+1)))
					for i := 0; i < len(writes); i += 256 {
						if err := d.WriteRadioEvents(ctx, writes[i:min(i+256, len(writes))]); err != nil {
							b.Fatal(err)
						}
					}

					events += ues * 20
				}

				b.ReportMetric(float64(events)/b.Elapsed().Seconds(), "events/s")
			})
		}
	}
}
