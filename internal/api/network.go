package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/network"
)

// HostNetwork says how the server is connected to the network.
type HostNetwork struct {
	Hostname      string             `json:"hostname,omitempty" doc:"The server's host name"`
	MDNSHostname  string             `json:"mdns_hostname,omitempty" doc:"Address on the local network, such as acasa.local"`
	Interfaces    []NetworkInterface `json:"interfaces" doc:"Network cards and tunnels on the server"`
	Gateways      []NetworkGateway   `json:"gateways" doc:"Default routes with a next-hop address for IPv4 and IPv6"`
	DNS           []string           `json:"dns" doc:"DNS server addresses"`
	SearchDomains []string           `json:"search_domains" doc:"DNS search domains"`
}

// NetworkInterface is one network card or tunnel on the server.
type NetworkInterface struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind" doc:"ethernet, wifi, bridge, bond, vlan, wireguard, tunnel, cellular, virtual or other. Treat unknown values as other"`
	State     string   `json:"state" doc:"up, down, dormant, lowerlayerdown or unknown. Treat unknown values as unknown"`
	LinkUp    bool     `json:"link_up" doc:"True when a link is active"`
	MAC       string   `json:"mac,omitempty" doc:"Hardware address, omitted when the interface has none"`
	MTU       *int     `json:"mtu,omitempty" doc:"Maximum packet size in bytes, omitted when unknown"`
	SpeedMbps *int     `json:"speed_mbps,omitempty" doc:"Link speed in megabits per second, omitted when unknown"`
	IPv4      []string `json:"ipv4" doc:"IPv4 addresses in CIDR notation"`
	IPv6      []string `json:"ipv6" doc:"IPv6 addresses in CIDR notation"`
}

// NetworkGateway is a default route out of the server.
type NetworkGateway struct {
	Family    string `json:"family" doc:"ipv4 or ipv6. Show unknown values as given"`
	Address   string `json:"address"`
	Interface string `json:"interface"`
	Metric    int64  `json:"metric" doc:"Lower metric is preferred"`
}

func toHostNetwork(s network.Status) HostNetwork {
	ifaces := make([]NetworkInterface, len(s.Interfaces))
	for i, iface := range s.Interfaces {
		v4 := make([]string, len(iface.IPv4))
		for j, p := range iface.IPv4 {
			v4[j] = p.String()
		}
		v6 := make([]string, len(iface.IPv6))
		for j, p := range iface.IPv6 {
			v6[j] = p.String()
		}
		var mtu *int
		if iface.MTU > 0 {
			v := iface.MTU
			mtu = &v
		}
		ifaces[i] = NetworkInterface{
			Name:      iface.Name,
			Kind:      iface.Kind,
			State:     iface.State,
			LinkUp:    iface.LinkUp,
			MAC:       iface.MAC,
			MTU:       mtu,
			SpeedMbps: iface.SpeedMbps,
			IPv4:      v4,
			IPv6:      v6,
		}
	}
	gateways := make([]NetworkGateway, len(s.Gateways))
	for i, g := range s.Gateways {
		gateways[i] = NetworkGateway{
			Family:    g.Family,
			Address:   g.Address.String(),
			Interface: g.Interface,
			Metric:    int64(g.Metric),
		}
	}
	dns := make([]string, len(s.DNS))
	for i, addr := range s.DNS {
		dns[i] = addr.String()
	}
	search := make([]string, len(s.SearchDomains))
	copy(search, s.SearchDomains)

	return HostNetwork{
		Hostname:      s.Hostname,
		MDNSHostname:  s.MDNSHostname,
		Interfaces:    ifaces,
		Gateways:      gateways,
		DNS:           dns,
		SearchDomains: search,
	}
}

func addNetwork(r *routes) {
	inspect := r.Network
	if inspect == nil {
		inspect = network.Inspect
	}
	add(r, admins, huma.Operation{
		OperationID: "get-host-network",
		Method:      http.MethodGet,
		Path:        "/api/v1/network",
		Summary:     "See how the server is connected to the network",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body HostNetwork }, error) {
		status, err := inspect(ctx)
		if err != nil {
			return nil, err
		}
		return &struct{ Body HostNetwork }{Body: toHostNetwork(status)}, nil
	})
}
