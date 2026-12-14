// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"fmt"

	"github.com/ellanetworks/core/decoder/utils"
	naslib "github.com/ellanetworks/core/nas"
)

type ExtendedDRXValue struct {
	Value                uint8  `json:"value"`
	PagingTimeWindow     uint8  `json:"paging_time_window"`
	WBS1Cycle            string `json:"wb_s1_cycle"`
	WBS1PagingTimeWindow string `json:"wb_s1_paging_time_window"`
}

func ExtendedDRX(e *naslib.ExtendedDRXParameters) *ExtendedDRXValue {
	if e == nil {
		return nil
	}

	return &ExtendedDRXValue{
		Value:                e.Value,
		PagingTimeWindow:     e.PagingTimeWindow,
		WBS1Cycle:            e.WBS1Cycle().String(),
		WBS1PagingTimeWindow: e.WBS1PagingTimeWindow().String(),
	}
}

func UsageSetting[T ~uint8](v *T) *utils.EnumField {
	if v == nil {
		return nil
	}

	name := ""

	switch *v {
	case 0:
		name = "voice centric"
	case 1:
		name = "data centric"
	}

	e := utils.NamedEnum(*v, name)

	return &e
}

func NBDRX[T interface {
	~uint8
	CycleT() uint16
}](p *T, unspecified string) *utils.EnumField {
	if p == nil {
		return nil
	}

	name := unspecified
	if t := (*p).CycleT(); t != 0 {
		name = fmt.Sprintf("T = %d", t)
	}

	e := utils.NamedEnum(uint8(*p), name)

	return &e
}
