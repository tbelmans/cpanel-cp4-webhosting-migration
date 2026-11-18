package verify

import (
	"net/url"
	"reflect"
	"testing"
)

const home = `<html><head>
<link rel="stylesheet" href="/templates/site/css/style.css?v=3">
<link rel="icon" href="https://www.example.be/favicon.ico">
<link rel="stylesheet" href="https://fonts.googleapis.com/css?family=Inter">
<script src="/media/js/app.js"></script>
<script src="https://www.googletagmanager.com/gtag.js"></script>
</head><body>
<a href="/">Home</a>
<a href="/diensten">Diensten</a>
<a href="https://www.example.be/werkwijze/">Werkwijze</a>
<a href="diensten">Diensten again (relative)</a>
<a href="#contact">Anchor</a>
<a href="mailto:info@example.be">Mail</a>
<a href="tel:+32">Call</a>
<a href="https://other.be/page">External</a>
<a href="/wp-admin/">Admin</a>
<a href="/shop/?add-to-cart=12">Buy</a>
<a href="/my-account/">Account</a>
<a href="/files/prijslijst.pdf">PDF</a>
<a href="/blog?page=2">Blog p2</a>
<a href="/contact" rel="nofollow">Contact</a>
<img src="/images/logo.png" srcset="/images/logo.png 1x, /images/logo@2x.png 2x">
<img src="https://demo1.cp4.example/images/hero.jpg">
<img src="data:image/png;base64,AAAA">
</body></html>`

func TestInternalLinks(t *testing.T) {
	base, _ := url.Parse("https://www.example.be/")
	got := internalLinks(home, base, "example.be", 10)
	want := []string{"/diensten", "/werkwijze/", "/blog?page=2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("internalLinks = %q, want %q", got, want)
	}
	if got := internalLinks(home, base, "example.be", 1); len(got) != 1 {
		t.Fatalf("limit not applied: %q", got)
	}
}

func TestOwnAssets(t *testing.T) {
	base, _ := url.Parse("https://example.be/")
	got := ownAssets([]page{{url: base, body: home}}, "example.be", "demo1.cp4.example", 20)
	want := []string{
		"/templates/site/css/style.css?v=3", "/favicon.ico", "/media/js/app.js",
		"/images/logo.png", "/images/logo@2x.png", "/images/hero.jpg",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ownAssets = %q, want %q", got, want)
	}
}
