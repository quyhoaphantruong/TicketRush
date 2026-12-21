package main

import "testing"

func TestStripeConfig(t *testing.T) {
	for _, tc := range []struct {
		key, hook string
		ok        bool
	}{
		{"sk_test_abc", "whsec_abc", true},
		{"rk_test_abc", "whsec_abc", true},
		{"", "whsec_abc", false},
		{"sk_test_abc", "", false},
		{"sk_live_abc", "whsec_abc", false}, // never real money
		{"rk_live_abc", "whsec_abc", false},
		{"sk_test_abc", "nope", false},
		{"sk_test_replace_me", "whsec_abc", false}, // .env.example placeholders
		{"sk_test_abc", "whsec_replace_me", false},
	} {
		t.Setenv("STRIPE_SECRET_KEY", tc.key)
		t.Setenv("STRIPE_WEBHOOK_SECRET", tc.hook)
		_, _, err := stripeConfig()
		if (err == nil) != tc.ok {
			t.Errorf("%q/%q: err = %v", tc.key, tc.hook, err)
		}
	}
}
