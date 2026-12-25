package apps

import (
	"strconv"

	"github.com/compose-spec/compose-go/v2/types"
)

// Web is where the gateway finds the web page of an app.
type Web struct {
	Service string
	Port    uint16 // inside the container
	Host    uint16 // on 127.0.0.1, chosen by acasa-hostd
}

// Port can't go through the gateway, such as DNS. The whole network reaches it,
// under the same number as inside the container.
type Port struct {
	Service  string
	Number   uint16
	Protocol string // tcp or udp
}

// taken are the ports of SSH, of acasa itself and of the gateway.
func taken(port uint16) bool {
	return port == 22 || port == 80 || port == 443 || port >= 8100 && port <= 8999
}

// publish adds the ports of app.yaml. A Compose file can't have any.
func publish(p *types.Project, app App) error {
	if app.Web.Port == 0 || app.Web.Host < 1024 || taken(app.Web.Host) {
		return refuse("port", "the web page can't use the port %d", app.Web.Host)
	}
	if err := open(p, app.Web.Service, types.ServicePortConfig{
		HostIP: "127.0.0.1", Target: uint32(app.Web.Port), Published: strconv.Itoa(int(app.Web.Host)), Protocol: "tcp",
	}); err != nil {
		return err
	}
	type number struct {
		port     uint16
		protocol string
	}
	seen := map[number]bool{{app.Web.Host, "tcp"}: true}
	for _, port := range app.Ports {
		n := number{port.Number, port.Protocol}
		if port.Number == 0 || taken(port.Number) || seen[n] || port.Protocol != "tcp" && port.Protocol != "udp" {
			return refuse("port", "the port %d/%s can't be used", port.Number, port.Protocol)
		}
		if port.Service == app.Web.Service && port.Number == app.Web.Port && port.Protocol == "tcp" {
			return refuse("port", "the web page is reachable only through the gateway")
		}
		seen[n] = true
		if err := open(p, port.Service, types.ServicePortConfig{
			Target: uint32(port.Number), Published: strconv.Itoa(int(port.Number)), Protocol: port.Protocol,
		}); err != nil {
			return err
		}
	}
	return nil
}

func open(p *types.Project, service string, port types.ServicePortConfig) error {
	s, ok := p.Services[service]
	if !ok {
		return refuse("port", "there is no service %q", service)
	}
	if s.NetworkMode == "host" { // it opens its ports itself
		return nil
	}
	port.Mode = "ingress" // what compose-go calls the usual kind
	s.Ports = append(s.Ports, port)
	p.Services[service] = s
	return nil
}
