package plans

import "testing"

// The Facebook e Instagram add-on on Base must come with Plataforma's posts.
func TestFacebookAddonPosts(t *testing.T) {
	var a *Addon
	for i := range steps[0].Addons {
		if steps[0].Addons[i].FeatureID == "facebook_instagram" {
			a = &steps[0].Addons[i]
		}
	}
	if a == nil {
		t.Fatal("no facebook_instagram add-on")
	}
	c := MustGet("base").Caps
	a.apply(&c, 1)
	if !c.Social || c.SocialPosts != MustGet("plataforma").Caps.SocialPosts {
		t.Fatalf("base + add-on: social=%v posts=%d", c.Social, c.SocialPosts)
	}
}
