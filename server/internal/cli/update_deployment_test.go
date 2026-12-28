package cli

import "testing"

func TestDeploymentReleaseBaseUsesSelfHostOrigin(t *testing.T) {
	got := DeploymentReleaseBase("https://yiyan.example", "https://yiyan.example")
	if got != "https://yiyan.example/releases/latest/download" {
		t.Fatalf("base = %q", got)
	}
	if got := DeploymentReleaseBase("", "https://api.multica.ai"); got != "" {
		t.Fatalf("cloud base = %q, want empty", got)
	}
}

func TestParseDeploymentAssetPicksThisPlatform(t *testing.T) {
	manifest := []byte("abc  multica-cli-4a56dd673-linux-amd64.tar.gz\n" +
		"def  multica-cli-4a56dd673-darwin-arm64.tar.gz\n")
	got, err := parseDeploymentAsset(manifest, "darwin", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "4a56dd673" || got.Name != "multica-cli-4a56dd673-darwin-arm64.tar.gz" || got.Checksum != "def" {
		t.Fatalf("asset = %+v", got)
	}
}
