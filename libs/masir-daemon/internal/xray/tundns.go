package xray

import "encoding/json"

// tunDNS returns what p's TUN inbound says about DNS; raw is empty without a TUN.
func tunDNS(p *Profile) (raw string, name string, servers []string, gateway []string, err error) {
	for _, in := range p.inbounds {
		if in.Tag != "tun-in" {
			continue
		}
		var config struct {
			Protocol string `json:"protocol"`
			Settings struct {
				Name    string   `json:"name"`
				DNS     []string `json:"dns"`
				Gateway []string `json:"gateway"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(in.JSON, &config); err != nil {
			return "", "", nil, nil, err
		}
		if config.Protocol == "tun" {
			return string(in.JSON), config.Settings.Name, config.Settings.DNS, config.Settings.Gateway, nil
		}
	}
	return "", "", nil, nil, nil
}
