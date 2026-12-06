package extract

import "testing"

func TestScalaArtifact(t *testing.T) {
	for _, tc := range []struct{ name, scala, cross, platform, want string }{
		{"cats-core", "2.13.16", "binary", "", "cats-core_2.13"},
		{"cats-core", "3.3.6", "binary", "", "cats-core_3"},
		{"cats-core", "3.3.6", "binary", "sjs1", "cats-core_sjs1_3"},
		{"kind-projector", "2.13.16", "full", "", "kind-projector_2.13.16"},
		{"guava", "3.3.6", "", "", "guava"},
	} {
		if got := ScalaArtifact(tc.name, tc.scala, tc.cross, tc.platform); got != tc.want {
			t.Errorf("%+v: got %s", tc, got)
		}
	}
	if ScalaBinary("") != "" || ScalaBinary("2.12.20") != "2.12" {
		t.Error("ScalaBinary")
	}
}
