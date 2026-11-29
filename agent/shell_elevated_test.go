package agent

import "testing"

func TestParseElevatedCommand(t *testing.T) {
	for _, command := range []string{
		"systemctl restart nginx",
		"docker restart api",
		"apt-get install -y nginx",
		"apt update",
	} {
		if _, _, err := parseElevatedCommand(command); err != nil {
			t.Fatalf("parseElevatedCommand(%q): %v", command, err)
		}
	}
	for _, command := range []string{
		"docker exec api sh",
		"systemctl edit nginx",
		"apt-get install -o APT::Update::Pre-Invoke::=evil nginx",
		"rm -rf /",
	} {
		if _, _, err := parseElevatedCommand(command); err == nil {
			t.Fatalf("unsafe elevated command accepted: %s", command)
		}
	}
}
