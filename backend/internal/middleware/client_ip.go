package middleware

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"
)

// ConfigureClientIP accepts forwarding information only from explicitly configured
// ingress peers. Call before registering routes or serving requests.
func ConfigureClientIP(router *gin.Engine, proxies []string) error {
	// Disable Gin's defaults, including platform headers that bypass peer checks.
	router.ForwardedByClientIP = false
	router.TrustedPlatform = ""
	router.AppEngine = false
	router.RemoteIPHeaders = []string{"X-Forwarded-For"}
	if err := router.SetTrustedProxies(nil); err != nil {
		return err
	}
	trusted := make([]string, 0, len(proxies))
	for _, value := range proxies {
		value = strings.TrimSpace(value)
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			addr, addrErr := netip.ParseAddr(value)
			if addrErr != nil || addr.Zone() != "" {
				return fmt.Errorf("TRUSTED_PROXY_CIDRS contains an invalid IP or CIDR")
			}
			addr = addr.Unmap()
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		// Normalize mapped IPv4 ranges before checking universal networks.
		if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return fmt.Errorf("TRUSTED_PROXY_CIDRS contains an unsafe mapped IPv4 network")
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefix = prefix.Masked()
		if prefix.Bits() == 0 || prefix.Addr().IsUnspecified() || prefix.Addr().IsMulticast() {
			return fmt.Errorf("TRUSTED_PROXY_CIDRS must contain specific ingress addresses or networks")
		}
		trusted = append(trusted, prefix.String())
	}
	if err := router.SetTrustedProxies(trusted); err != nil {
		return err
	}
	router.ForwardedByClientIP = len(trusted) > 0
	// Repeated XFF fields form one ordered chain. Gin otherwise reads only the
	// first field, which can omit the hop appended by the ingress.
	router.Use(func(c *gin.Context) {
		if values := c.Request.Header.Values("X-Forwarded-For"); len(values) > 1 {
			c.Request.Header.Set("X-Forwarded-For", strings.Join(values, ","))
		}
		c.Next()
	})
	return nil
}
