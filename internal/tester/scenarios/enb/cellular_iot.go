// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package enb

import (
	"context"
	"fmt"
	"time"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/enb"
	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"github.com/ellanetworks/core/internal/tester/scenarios/common"
	"github.com/ellanetworks/core/internal/tester/testutil"
	"github.com/ellanetworks/core/internal/tester/ue"
	"github.com/ellanetworks/core/internal/tester/ue/sidf"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/spf13/pflag"
)

const (
	micoIMSI  = "001017271246650"
	nbIoTIMSI = "001017271246651"
)

type micoParams struct {
	EllaAPIAddress string
	EllaAPIToken   string
}

func init() {
	scenarios.Register(scenarios.Scenario{
		Name: "enb/cellular_iot/mico",
		BindFlags: func(fs *pflag.FlagSet) any {
			p := &micoParams{}
			fs.StringVar(&p.EllaAPIAddress, "ella-api-address", "", "Ella Core API address")
			fs.StringVar(&p.EllaAPIToken, "ella-api-token", "", "Ella Core API token")

			return p
		},
		Run: func(ctx context.Context, env scenarios.Env, params any) error {
			return runEnbMICO(ctx, env, params.(*micoParams))
		},
		Fixture: func(_ scenarios.Env) scenarios.FixtureSpec {
			return scenarios.FixtureSpec{
				Subscribers: []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(micoIMSI, "")},
			}
		},
	})
}

func init() {
	scenarios.Register(scenarios.Scenario{
		Name: "enb/cellular_iot/nb_iot",
		BindFlags: func(fs *pflag.FlagSet) any {
			p := &micoParams{}
			fs.StringVar(&p.EllaAPIAddress, "ella-api-address", "", "Ella Core API address")
			fs.StringVar(&p.EllaAPIToken, "ella-api-token", "", "Ella Core API token")

			return p
		},
		Run: func(ctx context.Context, env scenarios.Env, params any) error {
			return runEnbNBIoT(ctx, env, params.(*micoParams))
		},
		Fixture: func(_ scenarios.Env) scenarios.FixtureSpec {
			return scenarios.FixtureSpec{
				Subscribers: []scenarios.SubscriberSpec{scenarios.DefaultSubscriberWith(nbIoTIMSI, "")},
			}
		},
	})
}

func runEnbMICO(ctx context.Context, env scenarios.Env, p *micoParams) error {
	if p.EllaAPIAddress == "" || p.EllaAPIToken == "" {
		return fmt.Errorf("--ella-api-address and --ella-api-token are required")
	}

	cl, err := client.New(&client.Config{BaseURL: p.EllaAPIAddress})
	if err != nil {
		return fmt.Errorf("create Ella client: %w", err)
	}

	cl.SetToken(p.EllaAPIToken)

	g := env.FirstGNB()

	ngeNB, err := enb.Start(
		scenarios.DefaultGNBID,
		scenarios.DefaultMCC,
		scenarios.DefaultMNC,
		scenarios.DefaultSST,
		scenarios.DefaultSD,
		scenarios.DefaultDNN,
		scenarios.DefaultTAC,
		"Ella-Core-Tester-ENB",
		env.FirstCore(),
		g.N2Address,
		g.N3Address,
	)
	if err != nil {
		return fmt.Errorf("error starting eNB: %v", err)
	}

	defer ngeNB.Close()

	ngeNB.CEModeB = true
	ngeNB.LTEM = true

	if _, err := ngeNB.WaitForMessage(gnb.Successful, ngap.ProcNGSetup, 1*time.Second); err != nil {
		return fmt.Errorf("did not receive NG Setup Response: %v", err)
	}

	t3324 := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit2Seconds, Value: 1}
	t3512 := nas.GPRSTimer3{Unit: nas.GPRSTimer3Unit1Hour, Value: 1}
	edrx := nas.ExtendedDRXParameters{PagingTimeWindow: 0, Value: 1}

	newUE, err := ue.NewUE(&ue.UEOpts{
		PDUSessionID:   scenarios.DefaultPDUSessionID,
		PDUSessionType: fgs.PDUSessionTypeIPv4,
		GnodeB:         ngeNB,
		Msin:           micoIMSI[5:],
		K:              scenarios.DefaultKey,
		OpC:            scenarios.DefaultOPC,
		Amf:            scenarios.DefaultAMF,
		Sqn:            scenarios.DefaultSequenceNumber,
		Mcc:            scenarios.DefaultMCC,
		Mnc:            scenarios.DefaultMNC,
		HomeNetworkPublicKey: sidf.HomeNetworkPublicKey{
			ProtectionScheme: sidf.NullScheme,
			PublicKeyID:      "0",
		},
		RoutingIndicator: scenarios.DefaultRoutingIndicator,
		DNN:              scenarios.DefaultDNN,
		Sst:              scenarios.DefaultSST,
		Sd:               scenarios.DefaultSD,
		IMEISV:           scenarios.DefaultIMEISV,
		UeSecurityCapability: testutil.GetUESecurityCapability(&testutil.UeSecurityCapability{
			Integrity: testutil.IntegrityAlgorithms{Nia2: true},
			Ciphering: testutil.CipheringAlgorithms{Nea0: true, Nea2: true},
		}),
		PowerSaving: ue.PowerSavingRequest{
			MICO:                 true,
			T3324:                &t3324,
			RequestedT3512:       &t3512,
			RequestedExtendedDRX: &edrx,
		},
	})
	if err != nil {
		return fmt.Errorf("could not create UE: %v", err)
	}

	ranUENGAPID := int64(scenarios.DefaultRANUENGAPID)
	ngeNB.AddUE(ranUENGAPID, newUE)

	reg, err := ngeNB.Register(newUE, ranUENGAPID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("initial registration procedure failed: %v", err)
	}

	accept := reg.Accept

	if accept.MICOIndication == nil {
		return fmt.Errorf("registration accept did not accept MICO mode")
	}

	if !sameDuration(accept.T3324, t3324) {
		return fmt.Errorf("registration accept T3324 %v, want %v", accept.T3324, t3324)
	}

	if !sameDuration(accept.T3512, t3512) {
		return fmt.Errorf("registration accept T3512 %v, want %v", accept.T3512, t3512)
	}

	if e := accept.NegotiatedExtendedDRX; e == nil || e.Value != edrx.Value || e.PagingTimeWindow != edrx.PagingTimeWindow {
		return fmt.Errorf("registration accept eDRX %v, want %v", e, edrx)
	}

	if err := ngeNB.ReleaseContext(newUE, ranUENGAPID, []uint8{scenarios.DefaultPDUSessionID}, gnb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to CM-IDLE: %w", err)
	}

	time.Sleep(4 * time.Second)

	if _, err := common.GetLocation(ctx, cl, newUE.UeSecurity.Supi, "ecid", ""); err == nil {
		return fmt.Errorf("located a UE in MICO mode")
	}

	if _, err := ngeNB.WaitForMessage(gnb.Initiating, ngap.ProcPaging, 3*time.Second); err == nil {
		return fmt.Errorf("paged a UE in MICO mode")
	}

	return nil
}

func sameDuration(got *nas.GPRSTimer3, want nas.GPRSTimer3) bool {
	if got == nil {
		return false
	}

	g, gok := got.Duration()
	w, wok := want.Duration()

	return gok && wok && g == w
}

func runEnbNBIoT(ctx context.Context, env scenarios.Env, p *micoParams) error {
	if p.EllaAPIAddress == "" || p.EllaAPIToken == "" {
		return fmt.Errorf("--ella-api-address and --ella-api-token are required")
	}

	cl, err := client.New(&client.Config{BaseURL: p.EllaAPIAddress})
	if err != nil {
		return fmt.Errorf("create Ella client: %w", err)
	}

	cl.SetToken(p.EllaAPIToken)

	g := env.FirstGNB()

	ngeNB, err := enb.StartNBIoT(
		scenarios.DefaultGNBID,
		scenarios.DefaultMCC,
		scenarios.DefaultMNC,
		scenarios.DefaultSST,
		scenarios.DefaultSD,
		scenarios.DefaultDNN,
		scenarios.DefaultTAC,
		"Ella-Core-Tester-ENB",
		env.FirstCore(),
		g.N2Address,
		g.N3Address,
	)
	if err != nil {
		return fmt.Errorf("error starting eNB: %v", err)
	}

	defer ngeNB.Close()

	if _, err := ngeNB.WaitForMessage(gnb.Successful, ngap.ProcNGSetup, 1*time.Second); err != nil {
		return fmt.Errorf("did not receive NG Setup Response: %v", err)
	}

	drx := fgs.NBN1DRXParameter(5)
	edrx := nas.ExtendedDRXParameters{PagingTimeWindow: 0, Value: 2}

	newUE, err := ue.NewUE(&ue.UEOpts{
		PDUSessionID:   scenarios.DefaultPDUSessionID,
		PDUSessionType: fgs.PDUSessionTypeIPv4,
		GnodeB:         ngeNB,
		Msin:           nbIoTIMSI[5:],
		K:              scenarios.DefaultKey,
		OpC:            scenarios.DefaultOPC,
		Amf:            scenarios.DefaultAMF,
		Sqn:            scenarios.DefaultSequenceNumber,
		Mcc:            scenarios.DefaultMCC,
		Mnc:            scenarios.DefaultMNC,
		HomeNetworkPublicKey: sidf.HomeNetworkPublicKey{
			ProtectionScheme: sidf.NullScheme,
			PublicKeyID:      "0",
		},
		RoutingIndicator: scenarios.DefaultRoutingIndicator,
		DNN:              scenarios.DefaultDNN,
		Sst:              scenarios.DefaultSST,
		Sd:               scenarios.DefaultSD,
		IMEISV:           scenarios.DefaultIMEISV,
		UeSecurityCapability: testutil.GetUESecurityCapability(&testutil.UeSecurityCapability{
			Integrity: testutil.IntegrityAlgorithms{Nia2: true},
			Ciphering: testutil.CipheringAlgorithms{Nea0: true, Nea2: true},
		}),
		PowerSaving: ue.PowerSavingRequest{
			RequestedExtendedDRX: &edrx,
			RequestedNBN1DRX:     &drx,
		},
	})
	if err != nil {
		return fmt.Errorf("could not create UE: %v", err)
	}

	ranUENGAPID := int64(scenarios.DefaultRANUENGAPID)
	ngeNB.AddUE(ranUENGAPID, newUE)

	reg, err := ngeNB.Register(newUE, ranUENGAPID, scenarios.DefaultPDUSessionID, registrationTimeout)
	if err != nil {
		return fmt.Errorf("initial registration procedure failed: %v", err)
	}

	accept := reg.Accept

	if d := accept.NegotiatedNBN1DRX; d == nil || *d != drx {
		return fmt.Errorf("registration accept NB-N1 mode DRX %v, want %d", d, drx)
	}

	if e := accept.NegotiatedExtendedDRX; e == nil || e.Value != edrx.Value || e.PagingTimeWindow != edrx.PagingTimeWindow {
		return fmt.Errorf("registration accept eDRX %v, want %v", e, edrx)
	}

	if f := accept.NetworkFeatureSupport; f != nil && (f.IMSVoPS3GPP || f.EMC != 0) {
		return fmt.Errorf("registration accept indicated IMS voice or emergency services in NB-N1 mode: %+v", f)
	}

	if err := ngeNB.ReleaseContext(newUE, ranUENGAPID, []uint8{scenarios.DefaultPDUSessionID}, gnb.CauseUserInactivity, releaseTimeout); err != nil {
		return fmt.Errorf("release to CM-IDLE: %w", err)
	}

	locateCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() { _, _ = common.GetLocation(locateCtx, cl, newUE.UeSecurity.Supi, "ecid", "") }()

	frame, err := ngeNB.WaitForMessage(gnb.Initiating, ngap.ProcPaging, 30*time.Second)
	if err != nil {
		return fmt.Errorf("await Paging: %w", err)
	}

	paging, err := ngap.ParsePaging(frame.Value)
	if err != nil {
		return fmt.Errorf("parse Paging: %w", err)
	}

	if paging.EUTRAPagingeDRXInformation != nil {
		return fmt.Errorf("paging carries E-UTRA eDRX information %+v for an NB-IoT UE", paging.EUTRAPagingeDRXInformation)
	}

	info := paging.NBIoTPagingeDRXInfo
	if info == nil || info.NBIoTPagingeDRXCycle != ngap.NBIoTPagingeDRXCycleHf2 || info.NBIoTPagingTimeWindow == nil || *info.NBIoTPagingTimeWindow != ngap.NBIoTPagingTimeWindowS1 {
		return fmt.Errorf("NB-IoT paging eDRX information %+v, want hf2 and s1", info)
	}

	if paging.NBIoTPagingDRX == nil || *paging.NBIoTPagingDRX != ngap.NBIoTPagingDRXRf512 {
		return fmt.Errorf("NB-IoT paging DRX %v, want rf512", paging.NBIoTPagingDRX)
	}

	return nil
}
