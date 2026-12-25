package conf

// JWTConfig contains composable session parameters, with Base64-encoded PEM keys and time limits in seconds.
// It does not read the environment automatically; the domain owning login decides configuration and key lifecycles.
type JWTConfig struct {
	PrivateKey         string   `mapstructure:"private_key"`
	PublicKey          string   `mapstructure:"-"`
	OldPublicKeys      []string `mapstructure:"old_public_keys"`
	Issuer             string   `mapstructure:"issuer"`
	Audience           string   `mapstructure:"audience"`
	CookieName         string   `mapstructure:"-"`
	ExpirySeconds      int      `mapstructure:"expiry_seconds"`
	RenewBeforeSeconds int      `mapstructure:"renew_before_seconds"`
	Secure             bool     `mapstructure:"secure"`
}
