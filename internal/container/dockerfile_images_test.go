package container

import (
	"reflect"
	"testing"
)

func TestDockerfileImages(t *testing.T) {
	cases := []struct {
		name       string
		dockerfile string
		args       []string
		want       []string
	}{
		{
			name:       "one stage",
			dockerfile: "FROM registry.example.com/acme/base:1\nRUN make\n",
			want:       []string{"registry.example.com/acme/base:1"},
		},
		{
			name: "stages, flags, case and scratch",
			dockerfile: "# a comment\nfrom --platform=$BUILDPLATFORM golang:1.23 AS Build\nRUN go build\n" +
				"FROM build AS test\nFROM scratch\nCOPY --from=build /out /out\n" +
				"COPY --from=0 /a /a\nCOPY --chown=1:1 --from=ghcr.io/astral-sh/uv:0.5 /uv /bin/\n",
			want: []string{"golang:1.23", "ghcr.io/astral-sh/uv:0.5"},
		},
		{
			name: "global args, defaults and build arguments",
			dockerfile: "ARG REGISTRY=registry.example.com\nARG VARIANT\nARG TAG=\"1.2\" OTHER=x\n" +
				"FROM ${REGISTRY}/acme/base:${TAG}${VARIANT}\n" +
				"ARG STAGE_ONLY=nope\nFROM $REGISTRY/acme/tools:${MISSING:-3}\n" +
				"FROM ${STAGE_ONLY}/x\nFROM ${UNDECLARED}/y\n",
			args: []string{"TAG=2.0", "UNUSED=1"},
			want: []string{"registry.example.com/acme/base:2.0", "registry.example.com/acme/tools:3"},
		},
		{
			name:       "continuation and comments inside it",
			dockerfile: "FROM \\\n# between\n  registry.example.com/a:1 \\\n  AS a\nFROM a\n",
			want:       []string{"registry.example.com/a:1"},
		},
		{
			name:       "escape directive",
			dockerfile: "# escape=`\nFROM `\n  registry.example.com/win:1\nRUN dir c:\\\n",
			want:       []string{"registry.example.com/win:1"},
		},
		{
			name: "heredoc bodies are not instructions",
			dockerfile: "FROM debian:bookworm\nRUN <<EOF\nFROM evil.example.com/not-an-image:1\nEOF\n" +
				"COPY <<-'END' /etc/x\n\tFROM other.example.com/no:1\n\tEND\nFROM registry.example.com/after:1\n",
			want: []string{"debian:bookworm", "registry.example.com/after:1"},
		},
		{
			name:       "not image references",
			dockerfile: "FROM --platform=linux/amd64\nFROM -bad\nFROM ${A\nCOPY --from=$X /a /a\nFROM ok.example.com/a:1\nFROM ok.example.com/a:1\n",
			want:       []string{"ok.example.com/a:1"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := dockerfileImages([]byte(c.dockerfile), c.args)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("images = %q, want %q", got, c.want)
			}
		})
	}
}

func TestImageRegistry(t *testing.T) {
	for ref, want := range map[string]string{
		"debian:bookworm":                        "docker.io",
		"acme/private:1":                         "docker.io",
		"docker.io/acme/private:1":               "docker.io",
		"index.docker.io/acme/private":           "docker.io",
		"registry-1.docker.io/acme/private":      "docker.io",
		"GHCR.io/acme/base:1":                    "ghcr.io",
		"registry.example.com:5000/a/b@sha256:1": "registry.example.com:5000",
		"localhost/a":                            "localhost",
		"localhost:5000/a":                       "localhost:5000",
	} {
		if got := imageRegistry(ref); got != want {
			t.Errorf("imageRegistry(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestSplitImageRef(t *testing.T) {
	for ref, want := range map[string][2]string{
		"debian":                                     {"debian", "latest"},
		"debian:bookworm":                            {"debian", "bookworm"},
		"registry.example.com:5000/a/b":              {"registry.example.com:5000/a/b", "latest"},
		"registry.example.com:5000/a/b:1.2":          {"registry.example.com:5000/a/b", "1.2"},
		"ghcr.io/a/b@sha256:abc":                     {"ghcr.io/a/b", "sha256:abc"},
		"ghcr.io/a/b:1@sha256:abc":                   {"ghcr.io/a/b", "sha256:abc"},
		"registry.example.com:5000/a/b:1@sha256:abc": {"registry.example.com:5000/a/b", "sha256:abc"},
	} {
		name, tag := splitImageRef(ref)
		if name != want[0] || tag != want[1] {
			t.Errorf("splitImageRef(%q) = %q, %q, want %q", ref, name, tag, want)
		}
	}
}

func TestRegistryRefused(t *testing.T) {
	refused := []string{
		"Error response from daemon: pull access denied for acme/private, repository does not exist or may require 'docker login': denied: requested access to the resource is denied",
		`Error response from daemon: Head "https://ghcr.io/v2/acme/base/manifests/1": unauthorized`,
		"Get https://registry.example.com/v2/: no basic auth credentials",
		"Error: initializing source docker://registry.example.com/a:1: reading manifest 1 in registry.example.com/a: authentication required",
		"ERROR: failed to solve: failed to authorize: failed to fetch oauth token: unexpected status from GET request to https://ghcr.io/token: 403 Forbidden",
		"error: denied: permission_denied: The token provided does not match expected scopes.",
		"Error: reading manifest: insufficient_scope: authorization failed",
	}
	for _, s := range refused {
		if !registryRefused(s) {
			t.Errorf("not taken for a refusal: %s", s)
		}
	}
	for _, s := range []string{
		"permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock",
		"dial unix /var/run/docker.sock: connect: permission denied: is the daemon running?",
		"Error response from daemon: manifest for debian:nope not found: manifest unknown",
		"toomanyrequests: You have reached your pull rate limit.",
	} {
		if registryRefused(s) {
			t.Errorf("taken for a refusal: %s", s)
		}
	}
}
