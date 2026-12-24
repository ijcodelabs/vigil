package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijcodelabs/vigil/internal/dockerapi"
	"github.com/ijcodelabs/vigil/internal/kube"
)

func TestContainerSetups(t *testing.T) {
	for user, root := range map[string]bool{"": true, "0": true, "root": true, "0:0": true, "root:wheel": true,
		"1000": false, "app": false, "1000:0": false} {
		if isRootUser(user) != root {
			t.Errorf("isRootUser(%q) = %v", user, !root)
		}
	}
	d := dockerSetup("abc", dockerapi.Setup{Name: "shop-api", Image: "acme/api:1", User: "app", PidMode: "host",
		NetworkMode: "bridge", IpcMode: "host", Binds: []dockerapi.Bind{{Source: "/etc", RW: false}}})
	if !d.HostPID || d.HostNetwork || !d.HostIPC || d.RunsAsRoot || len(d.Mounts) != 1 || d.Mounts[0].Writable || d.Name != "shop-api" {
		t.Errorf("docker setup: %+v", d)
	}
	k := podSetup(kube.Pod{Name: "api-1", Namespace: "prod", HostNetwork: true},
		kube.Container{Name: "api", ID: "k1", Privileged: true, HostMounts: []kube.HostMount{{Path: "/var/run", Writable: true}}})
	if k.Name != "prod/api-1/api" || !k.HostNetwork || !k.Privileged || len(k.Mounts) != 1 || !k.Mounts[0].Writable {
		t.Errorf("pod setup: %+v", k)
	}
}

// A container keeps its name when Docker answers the inspect and nothing
// else, as it may while the agent starts on a busy host.
func TestContainerSetupNameFromInspect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/abc/json" {
			http.Error(w, "busy", http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"Name":"/mail","Config":{"Image":"acme/mail:1"},"HostConfig":{"CapAdd":["SYS_PTRACE"]}}`))
	}))
	defer srv.Close()
	s, ok := containerSource{docker: dockerapi.NewHTTP(srv.URL)}.Setup(context.Background(), "abc")
	if !ok || s.Name != "mail" || len(s.CapAdd) != 1 {
		t.Errorf("setup %+v, %v", s, ok)
	}
}
