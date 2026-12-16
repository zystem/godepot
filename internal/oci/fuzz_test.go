package oci

import (
	"strings"
	"testing"
)

// FuzzParse: an accepted address gives an image that is the front of the path, and the address can be written again from its parts.
func FuzzParse(f *testing.F) {
	for _, p := range []string{"app/blobs/sha256:00", "app/blobs/uploads/", "app/blobs/uploads", "app/blobs/uploads/abc", "a/b/manifests/latest", "app/tags/list", "app/referrers/sha256:00", "blobs/blobs/x", "tags/tags/list", "", "/", "blobs/uploads/"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		r, ok := parse(p)
		if !ok {
			return
		}
		if !strings.HasPrefix(p, r.image) {
			t.Fatalf("%q gave the image %q", p, r.image)
		}
		if r.image == "" {
			return // CheckImage refuses it before anything is done with the route
		}
		var back string
		switch r.kind {
		case kBlob:
			back = r.image + "/blobs/" + r.ref
		case kManifest:
			back = r.image + "/manifests/" + r.ref
		case kUpload:
			back = r.image + "/blobs/uploads/" + r.ref
		case kReferrers:
			back = r.image + "/referrers/" + r.ref
		case kTags:
			back = r.image + "/tags/list"
		case kUploads:
			if p != r.image+"/blobs/uploads" && p != r.image+"/blobs/uploads/" {
				t.Fatalf("%q gave %+v", p, r)
			}
			return
		default:
			t.Fatalf("%q gave the kind %q", p, r.kind)
		}
		if back != p {
			t.Fatalf("%q gave %+v, written again %q", p, r, back)
		}
	})
}
