// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package suites

type Cell struct {
	Arch       string `json:"arch"`
	IPFamily   string `json:"ip_version"`
	AttachMode string `json:"attach_mode"`
}

type Profile struct {
	Name  string `json:"name"`
	Cells []Cell `json:"cells"`
}

var (
	ProfileFull = Profile{
		Name: "full",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv6", "xdp-generic"},
			{"amd64", "dualstack", "xdp-generic"},
			{"arm64", "ipv4", "xdp-generic"},
			{"arm64", "ipv6", "xdp-generic"},
			{"arm64", "dualstack", "xdp-generic"},
			{"amd64", "ipv4", "tcx"},
			{"amd64", "ipv6", "tcx"},
			{"arm64", "ipv4", "tcx"},
		},
	}

	ProfileClusterFamilies = Profile{
		Name: "cluster-families",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv6", "xdp-generic"},
			{"amd64", "dualstack", "xdp-generic"},
		},
	}

	ProfileFamiliesAttach = Profile{
		Name: "families-attach",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv4", "tcx"},
			{"amd64", "ipv6", "xdp-generic"},
			{"amd64", "ipv6", "tcx"},
		},
	}

	ProfileAttachPlusV6 = Profile{
		Name: "attach-plus-v6",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv4", "tcx"},
			{"amd64", "ipv6", "xdp-generic"},
		},
	}

	ProfileAttach = Profile{
		Name: "attach",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv4", "tcx"},
		},
	}

	ProfileFamilies = Profile{
		Name: "families",
		Cells: []Cell{
			{"amd64", "ipv4", "xdp-generic"},
			{"amd64", "ipv6", "xdp-generic"},
		},
	}

	ProfileMinimal = Profile{
		Name:  "minimal",
		Cells: []Cell{{"amd64", "ipv4", "xdp-generic"}},
	}
)

type Name string

const (
	Datapath4G       Name = "datapath-4g"
	Datapath5G       Name = "datapath-5g"
	Datapath5GVRF    Name = "datapath-5g-vrf"
	SRSRAN4G         Name = "srsran-4g"
	UE2UE            Name = "ue2ue"
	Framed           Name = "framed"
	Handover4G       Name = "handover-4g"
	Handover5G       Name = "handover-5g"
	Handover4GVRF    Name = "handover-4g-vrf"
	Handover5GVRF    Name = "handover-5g-vrf"
	BGP4G            Name = "bgp-4g"
	BGP5G            Name = "bgp-5g"
	BGP5GVRF         Name = "bgp-5g-vrf"
	FramedVRF        Name = "framed-vrf"
	HA               Name = "ha"
	HAVRF            Name = "ha-vrf"
	RollingUpgrade   Name = "rolling-upgrade"
	LegacyConversion Name = "legacy-conversion"
	HA3GPP4G         Name = "ha-3gpp-4g"
	HA3GPP5G         Name = "ha-3gpp-5g"
	SplitUPF         Name = "split-upf"
	APIMatrix        Name = "api-matrix"
	APIMatrixHA      Name = "api-matrix-ha"
	SMS              Name = "sms"
	HASMS            Name = "ha-sms"
	HASEPP           Name = "ha-sepp"
	IMS              Name = "ims"
	HAIMS            Name = "ha-ims"
	IMSSMS           Name = "ims-sms"
	Scale            Name = "scale"
	RANTrace         Name = "ran-trace"
	HAEncryption     Name = "ha-encryption"
	EncryptUpgrade   Name = "encryption-upgrade"
)

type Definition struct {
	Profile     Profile
	Timeout     string
	NeedsTester bool
	NeedsSMSC   bool
	NeedsIMS    bool
	Setup       string
	Topology    string
}

const gobgpPeerBuild = "docker build -t gobgp-peer:latest " +
	"-f integration/compose/bgp/Dockerfile.gobgp integration/compose/bgp/"

const vrfImageBuild = "sh integration/compose/vrf/build-image.sh"

const encryptionImageBuild = "sh integration/compose/ha-encryption/build-image.sh"

var Definitions = map[Name]Definition{
	Datapath4G:       {Profile: ProfileFull, Timeout: "30m", NeedsTester: true},
	Datapath5G:       {Profile: ProfileFull, Timeout: "30m", NeedsTester: true},
	SRSRAN4G:         {Profile: ProfileAttach, Timeout: "30m", NeedsTester: true},
	UE2UE:            {Profile: ProfileAttach, Timeout: "20m", NeedsTester: true},
	Framed:           {Profile: ProfileFamiliesAttach, Timeout: "20m", NeedsTester: true},
	FramedVRF:        {Profile: ProfileMinimal, Timeout: "20m", NeedsTester: true, Setup: vrfImageBuild, Topology: "vrf"},
	Handover4G:       {Profile: ProfileAttachPlusV6, Timeout: "15m", NeedsTester: true},
	Handover5G:       {Profile: ProfileAttachPlusV6, Timeout: "15m", NeedsTester: true},
	Handover4GVRF:    {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true, Setup: vrfImageBuild, Topology: "vrf"},
	Handover5GVRF:    {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true, Setup: vrfImageBuild, Topology: "vrf"},
	BGP4G:            {Profile: ProfileAttachPlusV6, Timeout: "15m", NeedsTester: true, Setup: gobgpPeerBuild},
	BGP5G:            {Profile: ProfileFamilies, Timeout: "15m", NeedsTester: true, Setup: gobgpPeerBuild},
	BGP5GVRF:         {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true, Setup: gobgpPeerBuild + " && " + vrfImageBuild, Topology: "vrf"},
	Datapath5GVRF:    {Profile: ProfileFamilies, Timeout: "15m", NeedsTester: true, Setup: vrfImageBuild, Topology: "vrf"},
	HA:               {Profile: ProfileClusterFamilies, Timeout: "15m"},
	HAVRF:            {Profile: ProfileMinimal, Timeout: "15m", Setup: vrfImageBuild, Topology: "vrf"},
	RollingUpgrade:   {Profile: ProfileMinimal, Timeout: "30m", NeedsTester: true, Setup: "integration/compose/ha-rolling/build-images.sh"},
	LegacyConversion: {Profile: ProfileMinimal, Timeout: "30m", Setup: "LEGACY_CHAIN=1 integration/compose/ha-rolling/build-images.sh"},
	HA3GPP4G:         {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true},
	HA3GPP5G:         {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true},
	SplitUPF:         {Profile: ProfileMinimal, Timeout: "20m", NeedsTester: true, Setup: gobgpPeerBuild},
	APIMatrix:        {Profile: ProfileMinimal, Timeout: "10m", NeedsTester: true},
	APIMatrixHA:      {Profile: ProfileMinimal, Timeout: "15m"},
	SMS:              {Profile: ProfileFamilies, Timeout: "20m", NeedsTester: true, NeedsSMSC: true},
	HASMS:            {Profile: ProfileMinimal, Timeout: "20m", NeedsTester: true, NeedsSMSC: true},
	HASEPP:           {Profile: ProfileMinimal, Timeout: "20m"},
	IMS:              {Profile: ProfileFamilies, Timeout: "15m", NeedsTester: true, NeedsIMS: true, Setup: "sudo modprobe -a esp4 esp6 xfrm_user"},
	HAIMS:            {Profile: ProfileMinimal, Timeout: "20m", NeedsTester: true, NeedsIMS: true, Setup: "sudo modprobe -a esp4 esp6 xfrm_user"},
	IMSSMS:           {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true, NeedsSMSC: true, NeedsIMS: true, Setup: "sudo modprobe -a esp4 esp6 xfrm_user"},
	Scale:            {Profile: ProfileMinimal, Timeout: "20m", NeedsTester: true},
	RANTrace:         {Profile: ProfileMinimal, Timeout: "15m", NeedsTester: true},
	HAEncryption:     {Profile: ProfileMinimal, Timeout: "45m", Setup: encryptionImageBuild},
	EncryptUpgrade:   {Profile: ProfileMinimal, Timeout: "45m", NeedsTester: true, Setup: "PRE_ENCRYPTION=1 integration/compose/ha-rolling/build-images.sh"},
}

var Exempt = map[string]string{
	"TestIntegrationSoakHA": "long-running soak, run on demand with ELLA_SOAK=1",
}
