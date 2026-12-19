// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/ellanetworks/core/client"
	"github.com/ellanetworks/core/internal/tester/scenarios"
	"golang.org/x/sync/errgroup"
)

func main() {
	api := flag.String("api", "http://127.0.0.1:5002", "")
	n := flag.Int("subscribers", 10000, "")
	start := flag.Int64("start-imsi", 1017000000001, "")
	ambr := flag.String("ambr", "10 Gbps", "")

	flag.Parse()

	ctx := context.Background()
	must := func(err error, what string) {
		if err != nil {
			log.Fatalf("%s: %v", what, err)
		}
	}

	c, err := client.New(&client.Config{BaseURL: *api})
	must(err, "client")

	if err := c.Initialize(ctx, &client.InitializeOptions{Email: "admin@ellanetworks.com", Password: "admin"}); err != nil {
		log.Printf("initialize: %v (continuing)", err)
	}

	must(c.Login(ctx, &client.LoginOptions{Email: "admin@ellanetworks.com", Password: "admin"}), "login")
	tok, err := c.CreateMyAPIToken(ctx, &client.CreateAPITokenOptions{Name: fmt.Sprintf("perf-%d", os.Getpid())})
	must(err, "token")
	c, err = client.New(&client.Config{BaseURL: *api, APIToken: tok.Token})
	must(err, "token client")

	must(c.UpdateOperatorID(ctx, &client.UpdateOperatorIDOptions{Mcc: scenarios.DefaultMCC, Mnc: scenarios.DefaultMNC}), "operator id")
	must(c.UpdateOperatorTracking(ctx, &client.UpdateOperatorTrackingOptions{SupportedTacs: []string{scenarios.DefaultTAC}}), "tracking")

	if err := c.UpdateSlice(ctx, scenarios.DefaultSliceName, &client.UpdateSliceOptions{Sst: scenarios.DefaultSST, Sd: scenarios.DefaultSD}); err != nil {
		must(c.CreateSlice(ctx, &client.CreateSliceOptions{Name: scenarios.DefaultSliceName, Sst: scenarios.DefaultSST, Sd: scenarios.DefaultSD}), "slice")
	}

	must(c.UpdateDataNetwork(ctx, &client.UpdateDataNetworkOptions{Name: scenarios.DefaultDNN, IPv4Pool: scenarios.DefaultUEIPv4Pool, DNS: scenarios.DefaultDNS, Mtu: scenarios.DefaultMTU}), "data network")

	if _, err := c.GetSliceDataNetwork(ctx, scenarios.DefaultSliceName, scenarios.DefaultDNN); err != nil {
		must(c.CreateSliceDataNetwork(ctx, scenarios.DefaultSliceName, &client.CreateSliceDataNetworkOptions{DataNetwork: scenarios.DefaultDNN}), "slice dn")
	}

	nat := false
	must(c.UpdateSliceDataNetwork(ctx, scenarios.DefaultSliceName, scenarios.DefaultDNN, &client.UpdateSliceDataNetworkOptions{NAT: &nat}), "nat off")

	must(c.UpdateProfile(ctx, scenarios.DefaultProfileName, &client.UpdateProfileOptions{UeAmbrUplink: *ambr, UeAmbrDownlink: *ambr}), "profile")
	must(c.UpdatePolicy(ctx, scenarios.DefaultPolicyName, &client.UpdatePolicyOptions{
		ProfileName: scenarios.DefaultProfileName, SliceName: scenarios.DefaultSliceName, DataNetworkName: scenarios.DefaultDNN,
		SessionAmbrUplink: *ambr, SessionAmbrDownlink: *ambr, Var5qi: 9, Arp: 15,
	}), "policy")

	var g errgroup.Group
	g.SetLimit(32)

	for i := range *n {
		g.Go(func() error {
			return c.CreateSubscriber(ctx, &client.CreateSubscriberOptions{
				Imsi: fmt.Sprintf("%015d", *start+int64(i)), Key: scenarios.DefaultKey, OPc: scenarios.DefaultOPC,
				SequenceNumber: scenarios.DefaultSequenceNumber, ProfileName: scenarios.DefaultProfileName,
			})
		})
	}

	must(g.Wait(), "subscribers")
	log.Printf("provisioned %d subscribers", *n)
}
