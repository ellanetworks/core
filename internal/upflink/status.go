// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

type Status struct {
	OwnerGeneration               uint64
	Shared                        bool
	TotalSessions, OwnedSessions  uint32
	SettingsWriter, SettingsReady bool
	Name, Boot                    string
	Capacity                      uint32
	Instances                     []string
	N6v4, N6v6                    string
	N3                            []string
}
