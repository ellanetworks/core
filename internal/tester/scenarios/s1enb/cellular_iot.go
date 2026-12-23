// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/s1enb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/internal/tester/scenarios/common"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"github.com/spf13/pflag"
)

const (
	powerSavingIMSI = "001017271246640"
	extendedDRXIMSI = "001017271246641"
	nbIoTIMSI       = "001017271246642"
	cpPingIMSI      = "001017271246643"
	cpIdleIMSI      = "001017271246644"
	cpPagingIMSI    = "001017271246645"
)

type cellularIoTParams struct {
	EllaAPIAddress string
	EllaAPIToken   string
}

func init() {
	for _, s := range []struct {
		name  string
		imsi  string
		run   func(context.Context, scenarios.Env, *client.Client) error
		usage bool
	}{
		{"s1enb/cellular_iot/power_saving", powerSavingIMSI, runS1ENBPowerSaving, false},
		{"s1enb/cellular_iot/extended_drx", extendedDRXIMSI, runS1ENBExtendedDRX, false},
		{"s1enb/cellular_iot/nb_iot", nbIoTIMSI, runS1ENBNBIoT, false},
		{"s1enb/cellular_iot/control_plane_ping", cpPingIMSI, runS1ENBControlPlanePing, true},
		{"s1enb/cellular_iot/control_plane_idle_uplink", cpIdleIMSI, runS1ENBControlPlaneIdleUplink, true},
		{"s1enb/cellular_iot/control_plane_paging", cpPagingIMSI, runS1ENBControlPlanePaging, true},
	} {
		scenarios.Register(scenarios.Scenario{
			Name: s.name,
			BindFlags: func(fs *pflag.FlagSet) any {
				p := &cellularIoTParams{}
				fs.StringVar(&p.EllaAPIAddress, "ella-api-address", "", "Ella Core API address")
				fs.StringVar(&p.EllaAPIToken, "ella-api-token", "", "Ella Core API token")

				return p
			},
			Run: func(ctx context.Context, env scenarios.Env, params any) error {
				p := params.(*cellularIoTParams)
				if p.EllaAPIAddress == "" || p.EllaAPIToken == "" {
					return fmt.Errorf("--ella-api-address and --ella-api-token are required")
				}

				cl, err := client.New(&client.Config{BaseURL: p.EllaAPIAddress})
				if err != nil {
					return fmt.Errorf("create Ella client: %w", err)
				}

				cl.SetToken(p.EllaAPIToken)

				return s.run(ctx, env, cl)
			},
			Fixture: func(_ scenarios.Env) scenarios.FixtureSpec {
				spec := scenarios.FixtureSpec{
					Subscribers: []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(s.imsi, "")},
				}

				if s.usage {
					spec.AssertUsageForIMSIs = []string{s.imsi}
				}

				return spec
			},
		})
	}
}

func attachCatM(env scenarios.Env, imsi string, req eps.PowerSavingRequest, extendedPeriodicTimer bool) (*s1enb.ENB, *s1enb.UE, *s1enb.AttachResult, error) {
	k, opc, err := defaultKeyAndOPc()
	if err != nil {
		return nil, nil, nil, err
	}

	e, err := startENB(env)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("start S1 eNB: %w", err)
	}

	e.CEModeB = true
	e.LTEM = true

	ue := e.NewUE(imsi, k, opc)
	ue.RequestPDNType(env.PDUSessionType())
	ue.RequestPowerSaving(req, extendedPeriodicTimer)

	res, err := e.Attach(ue, attachTimeout)
	if err != nil {
		_ = e.Close()
		return nil, nil, nil, fmt.Errorf("attach: %w", err)
	}

	if res.GUTI == nil {
		_ = e.Close()
		return nil, nil, nil, fmt.Errorf("attach completed without a GUTI")
	}

	if res.CEModeBRestricted == nil || *res.CEModeBRestricted != s1ap.CEModeBRestrictedNotRestricted {
		_ = e.Close()
		return nil, nil, nil, fmt.Errorf("initial context setup CE mode B restriction %v, want not restricted", res.CEModeBRestricted)
	}

	return e, ue, res, nil
}

func runS1ENBPowerSaving(ctx context.Context, env scenarios.Env, cl *client.Client) error {
	t3324 := nas.GPRSTimer2{Unit: nas.GPRSTimer2Unit2Seconds, Value: 1}
	t3412 := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Hour, Value: 1}

	e, _, res, err := attachCatM(env, powerSavingIMSI, eps.PowerSavingRequest{T3324: &t3324, T3412Extended: &t3412}, true)
	if err != nil {
		return err
	}

	defer func() { _ = e.Close() }()

	if g := res.PowerSaving.T3324; g == nil || *g != t3324 {
		return fmt.Errorf("attach accept T3324 %v, want %v", g, t3324)
	}

	if g := res.PowerSaving.T3412Extended; g == nil || *g != t3412 {
		return fmt.Errorf("attach accept T3412 extended %v, want %v", g, t3412)
	}

	if err := e.ReleaseContext(res.MMEUES1APID, res.ENBUES1APID, s1enb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	time.Sleep(4 * time.Second)

	if _, err := common.GetLocation(ctx, cl, "imsi-"+powerSavingIMSI, "ecid", "network_based"); err == nil {
		return fmt.Errorf("located a UE in power saving mode")
	}

	if p, err := e.WaitForPaging(3 * time.Second); err == nil {
		return fmt.Errorf("paged a UE in power saving mode: %+v", p.UEPagingID)
	}

	return nil
}

func runS1ENBExtendedDRX(ctx context.Context, env scenarios.Env, cl *client.Client) error {
	edrx := nas.ExtendedDRXParameters{PagingTimeWindow: 0, Value: 1}

	e, ue, res, err := attachCatM(env, extendedDRXIMSI, eps.PowerSavingRequest{ExtendedDRX: &edrx}, false)
	if err != nil {
		return err
	}

	defer func() { _ = e.Close() }()

	if g := res.PowerSaving.ExtendedDRX; g == nil || g.Value != edrx.Value || g.PagingTimeWindow != edrx.PagingTimeWindow {
		return fmt.Errorf("attach accept eDRX %v, want %v", g, edrx)
	}

	if err := e.ReleaseContext(res.MMEUES1APID, res.ENBUES1APID, s1enb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	errCh := make(chan error, 1)

	go func() {
		_, err := common.GetLocation(ctx, cl, "imsi-"+extendedDRXIMSI, "ecid", "network_based")
		errCh <- err
	}()

	paging, err := e.WaitForPaging(15 * time.Second)
	if err != nil {
		return fmt.Errorf("await Paging: %w", err)
	}

	info := paging.PagingeDRXInformation
	if info == nil || info.PagingeDRXCycle != s1ap.PagingeDRXCycleHf1 || info.PagingTimeWindow == nil || *info.PagingTimeWindow != s1ap.PagingTimeWindowS1 {
		return fmt.Errorf("paging eDRX information %+v, want hf1 and s1", info)
	}

	if paging.CEModeBRestricted == nil || *paging.CEModeBRestricted != s1ap.CEModeBRestrictedNotRestricted {
		return fmt.Errorf("paging CE mode B restriction %v, want not restricted", paging.CEModeBRestricted)
	}

	if _, err := e.ServiceRequestAnsweringPage(ue, res.GUTI, releaseTimeout, nil); err != nil {
		return fmt.Errorf("service request answering the page: %w", err)
	}

	if err := <-errCh; err != nil {
		return fmt.Errorf("location request that triggered the page: %w", err)
	}

	return nil
}

func runS1ENBNBIoT(ctx context.Context, env scenarios.Env, cl *client.Client) error {
	k, opc, err := defaultKeyAndOPc()
	if err != nil {
		return err
	}

	e, err := startENBOn(env, env.FirstCore(), 0, false, func(o *s1enb.StartOpts) { o.NBIoT = true })
	if err != nil {
		return fmt.Errorf("start NB-IoT S1 eNB: %w", err)
	}

	defer func() { _ = e.Close() }()

	drx := eps.NBS1DRXParameter(4)
	edrx := nas.ExtendedDRXParameters{PagingTimeWindow: 0, Value: 2}

	ue := e.NewUE(nbIoTIMSI, k, opc)
	ue.RequestPDNType(env.PDUSessionType())
	ue.RequestPowerSaving(eps.PowerSavingRequest{NBS1DRX: &drx, ExtendedDRX: &edrx}, false)

	res, err := e.Attach(ue, attachTimeout)
	if err != nil {
		return fmt.Errorf("attach: %w", err)
	}

	if g := res.PowerSaving.NBS1DRX; g == nil || *g != drx {
		return fmt.Errorf("attach accept DRX parameter in NB-S1 mode %v, want %d", g, drx)
	}

	if g := res.PowerSaving.ExtendedDRX; g == nil || g.Value != edrx.Value || g.PagingTimeWindow != edrx.PagingTimeWindow {
		return fmt.Errorf("attach accept eDRX %v, want %v", g, edrx)
	}

	if res.EMCBS || res.IMSVoPS {
		return fmt.Errorf("attach accept indicated emergency bearer services %t or IMS voice %t in NB-S1 mode", res.EMCBS, res.IMSVoPS)
	}

	if err := e.ReleaseContext(res.MMEUES1APID, res.ENBUES1APID, s1enb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to ECM-IDLE: %w", err)
	}

	errCh := make(chan error, 1)

	go func() {
		_, err := common.GetLocation(ctx, cl, "imsi-"+nbIoTIMSI, "ecid", "network_based")
		errCh <- err
	}()

	paging, err := e.WaitForPaging(30 * time.Second)
	if err != nil {
		return fmt.Errorf("await Paging: %w", err)
	}

	if paging.PagingeDRXInformation != nil {
		return fmt.Errorf("paging carries WB-E-UTRAN eDRX information %+v for an NB-IoT UE", paging.PagingeDRXInformation)
	}

	info := paging.NBIoTPagingeDRXInformation
	if info == nil || info.NBIoTpagingeDRXCycle != s1ap.NBIoTPagingeDRXCycleHf2 || info.NBIoTpagingTimeWindow == nil || *info.NBIoTpagingTimeWindow != s1ap.NBIoTPagingTimeWindowS1 {
		return fmt.Errorf("NB-IoT paging eDRX information %+v, want hf2 and s1", info)
	}

	if paging.NBIoTPagingDRX == nil || *paging.NBIoTPagingDRX != s1ap.NBIoTPagingDRXV256 {
		return fmt.Errorf("NB-IoT paging DRX %v, want v256", paging.NBIoTPagingDRX)
	}

	imsi, err := strconv.ParseUint(nbIoTIMSI, 10, 64)
	if err != nil {
		return err
	}

	if paging.NBIoTUEIdentityIndexValue == nil || uint64(*paging.NBIoTUEIdentityIndexValue) != imsi%4096 {
		return fmt.Errorf("NB-IoT UE identity index %v, want %d", paging.NBIoTUEIdentityIndexValue, imsi%4096)
	}

	if _, err := e.ServiceRequestAnsweringPage(ue, res.GUTI, releaseTimeout, nil); err != nil {
		return fmt.Errorf("service request answering the page: %w", err)
	}

	if err := <-errCh; err != nil {
		return fmt.Errorf("location request that triggered the page: %w", err)
	}

	return nil
}
