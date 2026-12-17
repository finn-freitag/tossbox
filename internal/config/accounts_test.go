package config

import "testing"

func TestOIDCDefaults(t *testing.T) {
	c := &Config{}
	if err := c.loadAccounts(); err != nil {
		t.Fatal(err)
	}
	if c.OIDC.LinkByEmail {
		t.Error("link by email must be off by default")
	}
	if !c.OIDC.AutoCreate {
		t.Error("auto create stays on by default")
	}
	t.Setenv("TOSSBOX_OIDC_LINK_BY_EMAIL", "true")
	c = &Config{}
	if err := c.loadAccounts(); err != nil || !c.OIDC.LinkByEmail {
		t.Errorf("explicit opt-in: %v %v", err, c.OIDC.LinkByEmail)
	}
}
