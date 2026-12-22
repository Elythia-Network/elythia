package config

import (
	"fmt"
	"net"
)

// LibreTranslateSource is the `libreTranslate` section of the config file
// (#4505, Elythia only).
type LibreTranslateSource struct {
	// AllowedPrivateNetworks lists the CIDRs that the translator may reach
	// directly, without the forward proxy and the private-network check.
	AllowedPrivateNetworks []string `mapstructure:"allowedPrivateNetworks"`
}

// resolveLibreTranslateNetworks checks libreTranslate.allowedPrivateNetworks.
//
// **読めない値は起動を止める。** allowedPrivateNetworks (全体の方) は読めない要素を
// 黙って飛ばすが、こちらは書いた人が「翻訳を内部の LibreTranslate へ届かせたい」と
// 明示したもので、飛ばすと翻訳だけが原因の分かりにくい形で失敗する。
func resolveLibreTranslateNetworks(src LibreTranslateSource) ([]string, error) {
	out := make([]string, 0, len(src.AllowedPrivateNetworks))
	for _, cidr := range src.AllowedPrivateNetworks {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return nil, fmt.Errorf("config: libreTranslate.allowedPrivateNetworks: %q is not a CIDR (e.g. 10.0.0.0/8, 127.0.0.1/32)", cidr)
		}
		out = append(out, cidr)
	}
	return out, nil
}
