// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/netutil"
	"github.com/ellanetworks/core/internal/upf/ebpf"
	"github.com/vishvananda/netlink"
	"gopkg.in/yaml.v2"
)

// Deprecated xdp.attach-mode values, mapped onto datapath.attach-mode.
const (
	AttachModeNative  = "native"
	AttachModeGeneric = "generic"
)

// datapath.attach-mode values, each one concrete mechanism. The automatic
// native-then-TCX chain is what an absent setting yields, so no value spells
// it.
const (
	DatapathXDPNative  = "xdp-native"
	DatapathTCX        = "tcx"
	DatapathXDPGeneric = "xdp-generic"

	// DatapathChain attaches driver-level XDP where the NIC supports it and
	// TCX otherwise. Generic XDP is never reached from here.
	DatapathChain = ""
)

const (
	// DefaultNGAPPort is the standard 5G N2 / NGAP SCTP port (3GPP TS 38.412).
	DefaultNGAPPort = 38412
	// DefaultS1APPort is the standard 4G S1-MME / S1AP SCTP port (3GPP TS 36.412).
	DefaultS1APPort = 36412

	DefaultDiameterPort = 3868

	DefaultN32Port = 443
)

// ErrNoInterfaceIP is returned when an interface exists but currently has no
// usable IP address of the requested family. The condition is transient during
// an interface flap, so callers may retry.
var ErrNoInterfaceIP = errors.New("no valid IP address found")

// AddressFamily specifies which IP address family to return when resolving an interface IP.
type AddressFamily int

const (
	// IPv4 filters for IPv4-only addresses.
	IPv4 AddressFamily = iota
	// IPv6 filters for IPv6-only addresses.
	IPv6
	// AnyFamily accepts any address family, preferring non-link-local IPv6 over IPv4.
	AnyFamily
)

const (
	LoggingSystemOutputStdout = "stdout"
	LoggingSystemOutputFile   = "file"
)

type DB struct {
	Path string
}

type DBYaml struct {
	Path string `yaml:"path"`
}

type APIYaml struct {
	Port int     `yaml:"port"`
	TLS  TLSYaml `yaml:"tls"`
}

type UPFYaml struct {
	Interfaces []string `yaml:"interfaces"`
}

type TLS struct {
	Cert string
	Key  string
}

type TLSYaml struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

type N2InterfaceYaml struct {
	Name     string `yaml:"name"`
	Address  string `yaml:"address"`
	Port     int    `yaml:"port"`
	NGAPPort int    `yaml:"ngap-port"`
	S1APPort int    `yaml:"s1ap-port"`
}

type N3InterfaceYaml struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
}

type N6InterfaceYaml struct {
	Name string `yaml:"name"`
}

type APIInterfaceYaml struct {
	Name    string  `yaml:"name"`
	Address string  `yaml:"address"`
	Port    int     `yaml:"port"`
	TLS     TLSYaml `yaml:"tls"`
}

type DiameterInterfaceYaml struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
	Port    int    `yaml:"port"`
}

type N32InterfaceYaml struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
	Port    int    `yaml:"port"`
}

type NetworkInstanceYaml struct {
	Name string          `yaml:"name"`
	N6   N6InterfaceYaml `yaml:"n6"`
}

type InterfacesYaml struct {
	N2               N2InterfaceYaml       `yaml:"n2"`
	N3               N3InterfaceYaml       `yaml:"n3"`
	N6               N6InterfaceYaml       `yaml:"n6"`
	NetworkInstances []NetworkInstanceYaml `yaml:"network-instances"`
	API              APIInterfaceYaml      `yaml:"api"`
	Diameter         DiameterInterfaceYaml `yaml:"diameter"`
	N32              N32InterfaceYaml      `yaml:"n32"`
}

// XDPYaml is the deprecated attach-mode block, still parsed so existing
// configs keep working; resolveAttachMode maps it onto DatapathYaml.
type XDPYaml struct {
	AttachMode string `yaml:"attach-mode"`
}

type DatapathYaml struct {
	AttachMode  string `yaml:"attach-mode"`
	MaxSessions *int   `yaml:"max-sessions"`
}

type SystemLoggingYaml struct {
	Level  string `yaml:"level"`
	Output string `yaml:"output"`
	Path   string `yaml:"path"`
}

type AuditLoggingYaml struct {
	Output string `yaml:"output"`
	Path   string `yaml:"path"`
}

type LoggingYaml struct {
	SystemLogging SystemLoggingYaml `yaml:"system"`
	AuditLogging  AuditLoggingYaml  `yaml:"audit"`
}

type TelemetryYaml struct {
	Enabled      bool   `yaml:"enabled"`
	OTLPEndpoint string `yaml:"otlp-endpoint"`
}

type ClusterYaml struct {
	Enabled           *bool    `yaml:"enabled"`
	NodeID            int      `yaml:"node-id"`
	BindAddress       string   `yaml:"bind-address"`
	AdvertiseAddress  string   `yaml:"advertise-address"`
	Peers             []string `yaml:"peers"`
	JoinToken         string   `yaml:"join-token"`
	JoinTimeout       string   `yaml:"join-timeout"`
	ProposeTimeout    string   `yaml:"propose-timeout"`
	SnapshotInterval  string   `yaml:"snapshot-interval"`
	SnapshotThreshold uint64   `yaml:"snapshot-threshold"`
	TrailingLogs      uint64   `yaml:"trailing-logs"`
	InitialSuffrage   string   `yaml:"initial-suffrage"`
}

type ConfigYAML struct {
	Mode       string         `yaml:"mode"`
	UPFLink    *UPFLink       `yaml:"upf-link"`
	Logging    LoggingYaml    `yaml:"logging"`
	DB         DBYaml         `yaml:"db"`
	Interfaces InterfacesYaml `yaml:"interfaces"`
	XDP        XDPYaml        `yaml:"xdp"`
	Datapath   DatapathYaml   `yaml:"datapath"`
	Telemetry  TelemetryYaml  `yaml:"telemetry"`
	Cluster    ClusterYaml    `yaml:"cluster"`
	Encryption EncryptionYaml `yaml:"encryption"`
}

type N2Interface struct {
	Name     string
	Address  string
	Port     int
	S1APPort int
}

type N3Interface struct {
	Name            string
	Address         string
	AddressExplicit bool
	VlanConfig      *VlanConfig
}

type N6Interface struct {
	Name       string
	VlanConfig *VlanConfig
}

type APIInterface struct {
	Name    string
	Address string
	Port    int
	TLS     TLS
}

type DiameterInterface struct {
	Enabled bool
	Name    string
	Address string
	Port    int
}

type N32Interface struct {
	Enabled bool
	Name    string
	Address string
	Port    int
}

type NetworkInstance struct {
	Name string
	N6   N6Interface
}

type Interfaces struct {
	N2               N2Interface
	N3               N3Interface
	N6               N6Interface
	NetworkInstances []NetworkInstance
	API              APIInterface
	Diameter         DiameterInterface
	N32              N32Interface
}

type Datapath struct {
	// AttachMode is one of the Datapath* mechanisms, or DatapathChain when
	// the operator did not pin one.
	AttachMode  string
	MaxSessions uint32
}

type AuditLogging struct {
	Output string
	Path   string
}

type SystemLogging struct {
	Level  string
	Output string
	Path   string
}

type Logging struct {
	SystemLogging SystemLogging
	AuditLogging  AuditLogging
}

type Telemetry struct {
	Enabled      bool
	OTLPEndpoint string // e.g., "otel-collector.default.svc:4317"
}

// Cluster holds the resolved cluster configuration. When Enabled is false the
// binary runs as a standalone single-server instance.
type Cluster struct {
	Enabled           bool
	NodeID            int
	BindAddress       string
	AdvertiseAddress  string
	Peers             []string
	JoinToken         string
	JoinTimeout       time.Duration
	ProposeTimeout    time.Duration
	SnapshotInterval  time.Duration
	SnapshotThreshold uint64
	TrailingLogs      uint64
	InitialSuffrage   string
}

type Config struct {
	Mode       string
	UPFLink    *UPFLink
	Logging    Logging
	DB         DB
	Interfaces Interfaces
	Datapath   Datapath
	Telemetry  Telemetry
	Cluster    Cluster
	Encryption Encryption
}

type VlanConfig struct {
	MasterInterface string
	VlanId          int
}

func Validate(filePath string) (Config, error) {
	config := Config{}

	configYaml, err := os.ReadFile(filePath) // #nosec: G304
	if err != nil {
		return Config{}, fmt.Errorf("cannot read config file: %w", err)
	}

	c := ConfigYAML{}

	// Strict unmarshalling: unknown keys must fail loudly so an operator
	// upgrading from an older layout is not left with silently-ignored
	// settings (e.g. the pre-auto-PKI cluster.tls / bootstrap-expect keys).
	if err := yaml.UnmarshalStrict(configYaml, &c); err != nil {
		return Config{}, fmt.Errorf("cannot unmarshal config file: %w", err)
	}

	config.Mode, err = validateMode(c.Mode, c.UPFLink)
	if err != nil {
		return Config{}, err
	}

	config.UPFLink = c.UPFLink

	if c.Logging == (LoggingYaml{}) {
		return Config{}, errors.New("logging is empty")
	}

	if c.Logging.SystemLogging == (SystemLoggingYaml{}) {
		return Config{}, errors.New("logging.system is empty")
	}

	if c.Logging.SystemLogging.Level == "" {
		return Config{}, errors.New("logging.system.level is empty")
	}

	if c.Logging.SystemLogging.Output == "" {
		return Config{}, errors.New("logging.system.output is empty")
	}

	if c.Logging.SystemLogging.Output != LoggingSystemOutputStdout && c.Logging.SystemLogging.Output != LoggingSystemOutputFile {
		return Config{}, errors.New("logging.system.output is invalid. Allowed values are: stdout, file")
	}

	if c.Logging.SystemLogging.Output == LoggingSystemOutputFile && c.Logging.SystemLogging.Path == "" {
		return Config{}, errors.New("logging.system.path is empty")
	}

	if c.Logging.AuditLogging == (AuditLoggingYaml{}) {
		return Config{}, errors.New("logging.audit is empty")
	}

	if c.Logging.AuditLogging.Output == "" {
		return Config{}, errors.New("logging.audit.output is empty")
	}

	if c.Logging.AuditLogging.Output != LoggingSystemOutputStdout && c.Logging.AuditLogging.Output != LoggingSystemOutputFile {
		return Config{}, errors.New("logging.audit.output is invalid. Allowed values are: stdout, file")
	}

	if c.Logging.AuditLogging.Output == LoggingSystemOutputFile && c.Logging.AuditLogging.Path == "" {
		return Config{}, errors.New("logging.audit.path is empty")
	}

	if config.Mode != UserPlane && c.DB == (DBYaml{}) {
		return Config{}, errors.New("db is empty")
	}

	if config.Mode != UserPlane && c.DB.Path == "" {
		return Config{}, errors.New("db.path is empty")
	}

	if reflect.DeepEqual(c.Interfaces, InterfacesYaml{}) {
		return Config{}, errors.New("interfaces is empty")
	}

	var (
		n2InterfaceName, n2Address, n3InterfaceName, n3Address, apiInterfaceName, apiAddress string
		networkInstances                                                                     []NetworkInstance
	)

	if config.Mode != UserPlane {
		if c.Interfaces.N2 == (N2InterfaceYaml{}) {
			return Config{}, errors.New("interfaces.n2 is empty")
		}

		n2InterfaceName, n2Address, err = getInterfaceNameAndAddress(c.Interfaces.N2.Name, c.Interfaces.N2.Address, IPv4)
		if err != nil {
			return Config{}, fmt.Errorf("interfaces.n2: %w", err)
		}
	}

	if config.Mode != ControlPlane {
		if c.Interfaces.N3 == (N3InterfaceYaml{}) {
			return Config{}, errors.New("interfaces.n3 is empty")
		}

		n3InterfaceName, n3Address, err = getInterfaceNameAndAddress(c.Interfaces.N3.Name, c.Interfaces.N3.Address, AnyFamily)
		if err != nil {
			return Config{}, fmt.Errorf("interfaces.n3: %w", err)
		}

		if c.Interfaces.N6 == (N6InterfaceYaml{}) {
			return Config{}, errors.New("interfaces.n6 is empty")
		}

		if c.Interfaces.N6.Name == "" {
			return Config{}, errors.New("interfaces.n6.name is empty")
		}

		if err := validateUserPlaneVRF(n3InterfaceName, c.Interfaces.N6.Name); err != nil {
			return Config{}, err
		}

		networkInstances, err = validateNetworkInstances(c.Interfaces.NetworkInstances, n3InterfaceName, c.Interfaces.N6.Name)
		if err != nil {
			return Config{}, err
		}
	}

	if config.Mode != UserPlane {
		if c.Interfaces.API == (APIInterfaceYaml{}) {
			return Config{}, errors.New("interfaces.api is empty")
		}

		apiInterfaceName, apiAddress, err = getInterfaceNameAndAddress(c.Interfaces.API.Name, c.Interfaces.API.Address, AnyFamily)
		if err != nil {
			return Config{}, fmt.Errorf("interfaces.api: %w", err)
		}

		if c.Interfaces.API.Port == 0 {
			return Config{}, errors.New("interfaces.api.port is empty")
		}

		if c.Interfaces.API.TLS.Cert != "" {
			if _, err := os.Stat(c.Interfaces.API.TLS.Cert); os.IsNotExist(err) {
				return Config{}, fmt.Errorf("cert file %s does not exist", c.Interfaces.API.TLS.Cert)
			}

			config.Interfaces.API.TLS.Cert = c.Interfaces.API.TLS.Cert
		}

		if c.Interfaces.API.TLS.Key != "" {
			if _, err := os.Stat(c.Interfaces.API.TLS.Key); os.IsNotExist(err) {
				return Config{}, fmt.Errorf("key file %s does not exist", c.Interfaces.API.TLS.Key)
			}

			if err := encryption.CheckPrivate(c.Interfaces.API.TLS.Key); err != nil {
				return Config{}, fmt.Errorf("interfaces.api.tls.key: %w", err)
			}

			config.Interfaces.API.TLS.Key = c.Interfaces.API.TLS.Key
		}

		if (c.Interfaces.API.TLS.Cert != "") != (c.Interfaces.API.TLS.Key != "") {
			return Config{}, errors.New("both interfaces.api.tls.cert and interfaces.api.tls.key must be provided together")
		}
	}

	attachMode, err := resolveAttachMode(c.XDP, c.Datapath)
	if err != nil {
		return Config{}, err
	}

	config.Datapath.AttachMode = attachMode

	maxSessions, err := resolveMaxSessions(c.Datapath.MaxSessions)
	if err != nil {
		return Config{}, err
	}

	config.Datapath.MaxSessions = maxSessions

	// Generic XDP attaches to the configured interface and lets the kernel
	// tag; every other mechanism attaches to the VLAN master, since native
	// XDP cannot attach to a VLAN netdev at all (no ndo_bpf). This runs
	// before the chain knows whether native or TCX wins, so both legs have
	// to resolve the same way.
	if config.Mode != ControlPlane {
		if attachMode != DatapathXDPGeneric {
			config.Interfaces.N3.VlanConfig, err = GetVLANConfigForInterfaceFunc(n3InterfaceName)
			if err != nil {
				return Config{}, fmt.Errorf("cannot get vlan config for interface %s: %w", n3InterfaceName, err)
			}

			config.Interfaces.N6.VlanConfig, err = GetVLANConfigForInterfaceFunc(c.Interfaces.N6.Name)
			if err != nil {
				return Config{}, fmt.Errorf("cannot get vlan config for interface %s: %w", c.Interfaces.N6.Name, err)
			}

			for i := range networkInstances {
				networkInstances[i].N6.VlanConfig, err = GetVLANConfigForInterfaceFunc(networkInstances[i].N6.Name)
				if err != nil {
					return Config{}, fmt.Errorf("cannot get vlan config for interface %s: %w", networkInstances[i].N6.Name, err)
				}
			}
		} else if err := validateGenericNetworkInstanceVLANs(n3InterfaceName, c.Interfaces.N6.Name, networkInstances); err != nil {
			return Config{}, err
		}

		config.Interfaces.NetworkInstances = networkInstances
	}

	if c.Telemetry.Enabled && c.Telemetry.OTLPEndpoint == "" {
		return Config{}, errors.New("telemetry.otlp-endpoint is empty when telemetry.enabled is true")
	}

	config.Logging.SystemLogging.Level = c.Logging.SystemLogging.Level
	config.Logging.SystemLogging.Output = c.Logging.SystemLogging.Output
	config.Logging.SystemLogging.Path = c.Logging.SystemLogging.Path
	config.Logging.AuditLogging.Output = c.Logging.AuditLogging.Output
	config.Logging.AuditLogging.Path = c.Logging.AuditLogging.Path
	config.DB.Path = c.DB.Path
	config.Interfaces.N3.Name = n3InterfaceName
	config.Interfaces.N3.Address = n3Address
	config.Interfaces.N3.AddressExplicit = c.Interfaces.N3.Address != ""
	config.Interfaces.N6.Name = c.Interfaces.N6.Name
	config.Telemetry.OTLPEndpoint = c.Telemetry.OTLPEndpoint

	config.Telemetry.Enabled = c.Telemetry.Enabled
	if config.Mode == UserPlane {
		if !reflect.DeepEqual(c.Cluster, ClusterYaml{}) {
			return Config{}, errors.New("user-plane workers cannot be cluster members; configure upf-link.cores instead")
		}

		return config, nil
	}

	if c.Interfaces.N2.Name != "" {
		config.Interfaces.N2.Name = n2InterfaceName
	} else {
		config.Interfaces.N2.Address = n2Address
	}

	ngapPort := c.Interfaces.N2.NGAPPort
	switch {
	case c.Interfaces.N2.Port != 0 && ngapPort != 0:
		return Config{}, errors.New("interfaces.n2.port is deprecated; set only interfaces.n2.ngap-port")
	case c.Interfaces.N2.Port != 0:
		logger.EllaLog.Warn("interfaces.n2.port is deprecated, use interfaces.n2.ngap-port")

		ngapPort = c.Interfaces.N2.Port
	case ngapPort == 0:
		ngapPort = DefaultNGAPPort
	}

	s1apPort := c.Interfaces.N2.S1APPort
	if s1apPort == 0 {
		s1apPort = DefaultS1APPort
	}

	for label, p := range map[string]int{"interfaces.n2.ngap-port": ngapPort, "interfaces.n2.s1ap-port": s1apPort} {
		if p < 1 || p > 65535 {
			return Config{}, fmt.Errorf("%s must be between 1 and 65535", label)
		}
	}

	if ngapPort == s1apPort {
		return Config{}, errors.New("interfaces.n2.ngap-port and interfaces.n2.s1ap-port must differ")
	}

	config.Interfaces.N2.Port = ngapPort
	config.Interfaces.N2.S1APPort = s1apPort

	if c.Interfaces.API.Name != "" {
		config.Interfaces.API.Name = apiInterfaceName
	} else {
		config.Interfaces.API.Address = apiAddress
	}

	config.Interfaces.API.Port = c.Interfaces.API.Port

	diameter, err := validateDiameterInterface(c.Interfaces.Diameter)
	if err != nil {
		return Config{}, err
	}

	config.Interfaces.Diameter = diameter

	n32, err := validateN32Interface(c.Interfaces.N32)
	if err != nil {
		return Config{}, err
	}

	config.Interfaces.N32 = n32

	cluster, err := validateCluster(c.Cluster)
	if err != nil {
		return Config{}, err
	}

	config.Cluster = cluster

	enc, err := validateEncryption(c.Encryption, c.DB.Path)
	if err != nil {
		return Config{}, err
	}

	config.Encryption = enc

	return config, nil
}

func validateDiameterInterface(d DiameterInterfaceYaml) (DiameterInterface, error) {
	if d == (DiameterInterfaceYaml{}) {
		return DiameterInterface{}, nil
	}

	name, address, err := getInterfaceNameAndAddress(d.Name, d.Address, AnyFamily)
	if err != nil {
		return DiameterInterface{}, fmt.Errorf("interfaces.diameter: %w", err)
	}

	port := d.Port
	if port == 0 {
		port = DefaultDiameterPort
	}

	if port < 1 || port > 65535 {
		return DiameterInterface{}, errors.New("interfaces.diameter.port must be between 1 and 65535")
	}

	out := DiameterInterface{Enabled: true, Port: port}

	if d.Name != "" {
		out.Name = name
	} else {
		out.Address = address
	}

	return out, nil
}

func validateN32Interface(n N32InterfaceYaml) (N32Interface, error) {
	if n == (N32InterfaceYaml{}) {
		return N32Interface{}, nil
	}

	name, address, err := getInterfaceNameAndAddress(n.Name, n.Address, AnyFamily)
	if err != nil {
		return N32Interface{}, fmt.Errorf("interfaces.n32: %w", err)
	}

	port := n.Port
	if port == 0 {
		port = DefaultN32Port
	}

	if port < 1 || port > 65535 {
		return N32Interface{}, errors.New("interfaces.n32.port must be between 1 and 65535")
	}

	out := N32Interface{Enabled: true, Port: port}

	if n.Name != "" {
		out.Name = name
	} else {
		out.Address = address
	}

	return out, nil
}

func getInterfaceNameAndAddress(interfaceName string, address string, family AddressFamily) (string, string, error) {
	if interfaceName != "" && address != "" {
		return "", "", errors.New("interface name and address cannot be both set")
	}

	if interfaceName == "" && address == "" {
		return "", "", errors.New("interface name or address must be set")
	}

	if interfaceName != "" {
		interfaceExists, err := InterfaceExists(interfaceName)
		if !interfaceExists {
			return "", "", fmt.Errorf("interface name %s does not exist on the host: %w", interfaceName, err)
		}

		computedAddress, err := GetInterfaceIP(interfaceName, family)
		if err != nil {
			return "", "", fmt.Errorf("cannot get IP address for interface %s: %w", interfaceName, err)
		}

		return interfaceName, computedAddress, nil
	}

	if address != "" {
		if net.ParseIP(address) == nil {
			return "", "", fmt.Errorf("interface address %s is not a valid IP address", address)
		}

		computedInterfaceName, err := GetInterfaceName(address)
		if err != nil {
			return "", "", fmt.Errorf("cannot get interface name for IP address %s: %w", address, err)
		}

		return computedInterfaceName, address, nil
	}

	return "", "", nil
}

var CheckInterfaceExistsFunc = func(name string) (bool, error) {
	networkInterface, err := net.InterfaceByName(name)
	if err != nil {
		return false, err
	}

	if networkInterface == nil {
		return false, nil
	}

	return true, nil
}

var GetInterfaceIPFunc = func(name string, family AddressFamily) (string, error) {
	addresses, err := UsableInterfaceAddrs(name)
	if err != nil {
		return "", err
	}

	var ipv4Fallback string

	for _, addr := range addresses {
		switch family {
		case IPv4:
			if addr.Is4() {
				return addr.String(), nil
			}
		case IPv6:
			if addr.Is6() {
				return addr.String(), nil
			}
		case AnyFamily:
			if addr.Is6() {
				return addr.String(), nil
			}

			if addr.Is4() && ipv4Fallback == "" {
				ipv4Fallback = addr.String()
			}
		}
	}

	if family == AnyFamily && ipv4Fallback != "" {
		return ipv4Fallback, nil
	}

	return "", ErrNoInterfaceIP
}

var GetInterfaceNameFunc = func(address string) (string, error) {
	if address == "" {
		return "", errors.New("address is empty")
	}

	interfaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("cannot list network interfaces: %w", err)
	}

	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			return "", err
		}

		for _, addr := range addresses {
			if ip, _, err := net.ParseCIDR(addr.String()); err == nil {
				if ip.String() == address {
					return iface.Name, nil
				}
			}
		}
	}

	return "", nil
}

func resolveMaxSessions(n *int) (uint32, error) {
	if n == nil {
		return 0, nil
	}

	if *n < 1 || *n > ebpf.MaxSessionsLimit {
		return 0, fmt.Errorf("datapath.max-sessions must be between 1 and %d, got %d", ebpf.MaxSessionsLimit, *n)
	}

	return uint32(*n), nil
}

// resolveAttachMode reduces datapath.attach-mode and the deprecated
// xdp.attach-mode block to a single mechanism. An unset value is
// DatapathChain, not an error.
func resolveAttachMode(x XDPYaml, d DatapathYaml) (string, error) {
	if x.AttachMode != "" && d.AttachMode != "" {
		return "", errors.New("xdp.attach-mode and datapath.attach-mode are both set. xdp.attach-mode is deprecated: keep only datapath.attach-mode")
	}

	if d.AttachMode != "" {
		switch d.AttachMode {
		case DatapathXDPNative, DatapathTCX, DatapathXDPGeneric:
			return d.AttachMode, nil
		}

		return "", fmt.Errorf("datapath.attach-mode is invalid. Allowed values are: %s, %s, %s",
			DatapathXDPNative, DatapathTCX, DatapathXDPGeneric)
	}

	switch x.AttachMode {
	case "":
		return DatapathChain, nil
	case AttachModeNative:
		logger.EllaLog.Warn("xdp.attach-mode is deprecated, use datapath.attach-mode: " + DatapathXDPNative)
		return DatapathXDPNative, nil
	case AttachModeGeneric:
		logger.EllaLog.Warn("xdp.attach-mode is deprecated, use datapath.attach-mode: " + DatapathXDPGeneric)
		return DatapathXDPGeneric, nil
	}

	return "", errors.New("xdp.attach-mode is invalid. Allowed values are: native, generic")
}

var VRFDeviceForInterfaceFunc = netutil.VRFDeviceForInterface

func vrfDomainName(vrf string) string {
	if vrf == "" {
		return "the main routing table"
	}

	return fmt.Sprintf("VRF %q", vrf)
}

func validateNetworkInstances(instances []NetworkInstanceYaml, n3Name, n6Name string) ([]NetworkInstance, error) {
	names := map[string]struct{}{models.DefaultNetworkInstanceName: {}}
	interfaces := map[string]string{n3Name: "interfaces.n3", n6Name: "interfaces.n6"}
	out := make([]NetworkInstance, 0, len(instances))

	for i, ni := range instances {
		field := fmt.Sprintf("interfaces.network-instances[%d]", i)

		switch {
		case ni.Name == "":
			return nil, fmt.Errorf("%s.name is empty", field)
		case !models.ValidNetworkInstanceName(ni.Name):
			return nil, fmt.Errorf("%s.name %q is not a valid network instance name: lowercase labels of letters, digits and hyphens, at most 62 characters", field, ni.Name)
		case ni.N6.Name == "":
			return nil, fmt.Errorf("%s.n6.name is empty", field)
		}

		if _, dup := names[ni.Name]; dup {
			if ni.Name == models.DefaultNetworkInstanceName {
				return nil, fmt.Errorf("%s.name: %q is the network instance of interfaces.n6", field, ni.Name)
			}

			return nil, fmt.Errorf("%s.name: network instance %q is defined twice", field, ni.Name)
		}

		if owner, used := interfaces[ni.N6.Name]; used {
			return nil, fmt.Errorf("%s.n6.name: interface %s is already used by %s", field, ni.N6.Name, owner)
		}

		exists, err := InterfaceExists(ni.N6.Name)
		if err != nil {
			return nil, fmt.Errorf("%s.n6.name: %w", field, err)
		}

		if !exists {
			return nil, fmt.Errorf("%s.n6.name: interface %s does not exist", field, ni.N6.Name)
		}

		names[ni.Name] = struct{}{}
		interfaces[ni.N6.Name] = field
		out = append(out, NetworkInstance{Name: ni.Name, N6: N6Interface{Name: ni.N6.Name}})
	}

	return out, nil
}

func validateGenericNetworkInstanceVLANs(n3Name, n6Name string, instances []NetworkInstance) error {
	if len(instances) == 0 {
		return nil
	}

	type datapathInterface struct {
		name, field string
		instance    bool
	}

	all := []datapathInterface{{name: n3Name, field: "interfaces.n3"}, {name: n6Name, field: "interfaces.n6"}}
	for i, ni := range instances {
		all = append(all, datapathInterface{name: ni.N6.Name, field: fmt.Sprintf("interfaces.network-instances[%d].n6", i), instance: true})
	}

	byName := make(map[string]datapathInterface, len(all))
	for _, iface := range all {
		byName[iface.name] = iface
	}

	for _, iface := range all {
		vlan, err := GetVLANConfigForInterfaceFunc(iface.name)
		if err != nil {
			return fmt.Errorf("cannot get vlan config for interface %s: %w", iface.name, err)
		}

		if vlan == nil {
			continue
		}

		parent, attached := byName[vlan.MasterInterface]
		if !attached || (!iface.instance && !parent.instance) {
			continue
		}

		return fmt.Errorf("%s (%s) is a VLAN of %s, the interface of %s: with datapath.attach-mode %s the datapath on %s cannot tell the two apart, use %s or %s",
			iface.field, iface.name, parent.name, parent.field, DatapathXDPGeneric, parent.name, DatapathTCX, DatapathXDPNative)
	}

	return nil
}

func validateUserPlaneVRF(n3Name, n6Name string) error {
	n3VRF, err := VRFDeviceForInterfaceFunc(n3Name)
	if err != nil {
		return fmt.Errorf("cannot resolve VRF for interfaces.n3 (%s): %w", n3Name, err)
	}

	n6VRF, err := VRFDeviceForInterfaceFunc(n6Name)
	if err != nil {
		return fmt.Errorf("cannot resolve VRF for interfaces.n6 (%s): %w", n6Name, err)
	}

	if n3VRF != n6VRF {
		return fmt.Errorf("interfaces.n3 (%s) is in %s but interfaces.n6 (%s) is in %s; n3 and n6 must be in the same VRF",
			n3Name, vrfDomainName(n3VRF), n6Name, vrfDomainName(n6VRF))
	}

	return nil
}

var GetVLANConfigForInterfaceFunc = func(name string) (*VlanConfig, error) {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil, err
	}

	if link.Type() == "vlan" {
		vlanLink := link.(*netlink.Vlan)

		parentLink, err := netlink.LinkByIndex(vlanLink.ParentIndex)
		if err != nil {
			return nil, err
		}

		config := VlanConfig{MasterInterface: parentLink.Attrs().Name, VlanId: vlanLink.VlanId}

		return &config, nil
	}

	return nil, nil
}

func GetInterfaceIP(name string, family AddressFamily) (string, error) {
	return GetInterfaceIPFunc(name, family)
}

func InterfaceExists(name string) (bool, error) {
	return CheckInterfaceExistsFunc(name)
}

func GetInterfaceName(address string) (string, error) {
	return GetInterfaceNameFunc(address)
}

var GetInterfaceIPsFunc = func(name string) ([]string, error) {
	addresses, err := UsableInterfaceAddrs(name)
	if err != nil {
		return nil, err
	}

	var ips []string

	for _, addr := range addresses {
		if addr.IsLoopback() {
			continue
		}

		ips = append(ips, addr.String())
	}

	return ips, nil
}

func GetInterfaceIPs(name string) ([]string, error) {
	return GetInterfaceIPsFunc(name)
}

const maxClusterNodeID = 63

func warnUnclusteredSettings(c ClusterYaml) {
	set := make([]string, 0, 5)

	if c.Enabled != nil && *c.Enabled {
		set = append(set, "enabled")
	}

	if c.NodeID != 0 {
		set = append(set, "node-id")
	}

	if len(c.Peers) > 0 {
		set = append(set, "peers")
	}

	if strings.TrimSpace(c.JoinToken) != "" {
		set = append(set, "join-token")
	}

	if len(set) == 0 {
		return
	}

	logger.EllaLog.Warn("cluster.bind-address is not set, so this node runs standalone and these settings are ignored: cluster." +
		strings.Join(set, ", cluster."))
}

func warnDeprecatedClusterSettings(c ClusterYaml) {
	if len(c.Peers) > 0 {
		logger.EllaLog.Warn("cluster.peers is deprecated and is read only on this node's first boot; " +
			"send seed addresses to POST /api/v1/cluster/join instead")
	}

	if strings.TrimSpace(c.JoinToken) != "" {
		logger.EllaLog.Warn("cluster.join-token is deprecated and leaks a live credential into the config file " +
			"and support bundles; send the token to POST /api/v1/cluster/join instead")
	}

	if c.InitialSuffrage != "" {
		logger.EllaLog.Warn("cluster.initial-suffrage is deprecated; set suffrage on the POST /api/v1/cluster/join request instead")
	}

	if c.Enabled != nil {
		logger.EllaLog.Warn("cluster.enabled is deprecated and ignored; clustering follows cluster.bind-address, which is set on this node")
	}

	if c.NodeID != 0 {
		logger.EllaLog.Warn("cluster.node-id is deprecated and no longer sets this node's identity; a node generates its own on first boot")
	}
}

func validateCluster(c ClusterYaml) (Cluster, error) {
	if c.BindAddress == "" {
		warnUnclusteredSettings(c)

		return Cluster{}, nil
	}

	warnDeprecatedClusterSettings(c)

	if c.NodeID != 0 && (c.NodeID < 1 || c.NodeID > maxClusterNodeID) {
		return Cluster{}, fmt.Errorf("cluster.node-id must be between 1 and %d (constrained by the 6-bit AMF Pointer field), got %d", maxClusterNodeID, c.NodeID)
	}

	bindAddress := c.BindAddress

	if _, _, err := net.SplitHostPort(bindAddress); err != nil {
		return Cluster{}, fmt.Errorf("cluster.bind-address %q is not a valid host:port: %w", bindAddress, err)
	}

	advertiseAddress := c.AdvertiseAddress
	if advertiseAddress == "" {
		advertiseAddress = bindAddress
	}

	if _, _, err := net.SplitHostPort(advertiseAddress); err != nil {
		return Cluster{}, fmt.Errorf("cluster.advertise-address %q is not a valid host:port: %w", advertiseAddress, err)
	}

	advHost, _, _ := net.SplitHostPort(advertiseAddress)
	if ip := net.ParseIP(advHost); ip != nil && ip.IsUnspecified() {
		return Cluster{}, fmt.Errorf("cluster.advertise-address %q must not use an unspecified IP (0.0.0.0 / ::)", advertiseAddress)
	}

	selfFound := len(c.Peers) == 0

	for i, peer := range c.Peers {
		if _, _, err := net.SplitHostPort(peer); err != nil {
			if strings.Contains(peer, "://") {
				return Cluster{}, fmt.Errorf("cluster.peers[%d] %q looks like a URL; peers must be host:port (e.g. 10.0.0.1:7000), not a URL", i, peer)
			}

			return Cluster{}, fmt.Errorf("cluster.peers[%d] %q is not a valid host:port: %w", i, peer, err)
		}

		if peer == advertiseAddress {
			selfFound = true
		}
	}

	if !selfFound {
		return Cluster{}, fmt.Errorf("cluster.peers must include this node's advertise-address %q", advertiseAddress)
	}

	joinToken := strings.TrimSpace(c.JoinToken)

	if joinToken != "" {
		if strings.ContainsAny(joinToken, " \t\r\n") {
			return Cluster{}, errors.New("cluster.join-token must not contain whitespace")
		}

		// The on-wire token is base64url(1 + 4 + JSON(claims) + 32) and
		// in practice never under ~100 bytes. Anything shorter indicates
		// a truncated paste rather than a real token; reject early with
		// a clear error instead of waiting for the issuer to fail.
		const minJoinTokenLen = 64
		if len(joinToken) < minJoinTokenLen {
			return Cluster{}, fmt.Errorf("cluster.join-token is too short (%d chars, expected \u2265%d); looks truncated", len(joinToken), minJoinTokenLen)
		}
	}

	if joinToken != "" && len(c.Peers) == 0 {
		return Cluster{}, errors.New("cluster.join-token is set but cluster.peers is empty: list at least one address of a node already in the cluster, or drop the token and join via POST /api/v1/cluster/join")
	}

	// Cluster TLS is bootstrapped in-band (see internal/cluster/pkiissuer);
	// there are no longer any operator-provided cert paths to validate.

	var (
		joinTimeout time.Duration
		err         error
	)

	if c.JoinTimeout != "" {
		joinTimeout, err = time.ParseDuration(c.JoinTimeout)
		if err != nil {
			return Cluster{}, fmt.Errorf("cluster.join-timeout %q: %w", c.JoinTimeout, err)
		}
	}

	var proposeTimeout time.Duration

	if c.ProposeTimeout != "" {
		proposeTimeout, err = time.ParseDuration(c.ProposeTimeout)
		if err != nil {
			return Cluster{}, fmt.Errorf("cluster.propose-timeout %q: %w", c.ProposeTimeout, err)
		}
	}

	var snapshotInterval time.Duration

	if c.SnapshotInterval != "" {
		snapshotInterval, err = time.ParseDuration(c.SnapshotInterval)
		if err != nil {
			return Cluster{}, fmt.Errorf("cluster.snapshot-interval %q: %w", c.SnapshotInterval, err)
		}
	}

	initialSuffrage := c.InitialSuffrage
	if initialSuffrage == "" {
		initialSuffrage = "voter"
	}

	if initialSuffrage != "voter" && initialSuffrage != "nonvoter" {
		return Cluster{}, fmt.Errorf("cluster.initial-suffrage must be \"voter\" or \"nonvoter\", got %q", initialSuffrage)
	}

	return Cluster{
		Enabled:           true,
		NodeID:            c.NodeID,
		BindAddress:       bindAddress,
		AdvertiseAddress:  advertiseAddress,
		Peers:             c.Peers,
		JoinToken:         joinToken,
		JoinTimeout:       joinTimeout,
		ProposeTimeout:    proposeTimeout,
		SnapshotInterval:  snapshotInterval,
		SnapshotThreshold: c.SnapshotThreshold,
		TrailingLogs:      c.TrailingLogs,
		InitialSuffrage:   initialSuffrage,
	}, nil
}
