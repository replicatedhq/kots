package k8sutil

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
)

func TestServiceForwardPreservesAPIServerPrefix(t *testing.T) {
	const prefix = "/k8s/clusters/example"
	const podForwardPath = "/api/v1/namespaces/default/pods/example-pod/portforward"
	requestPath := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case prefix + "/api/v1/services":
			_ = json.NewEncoder(w).Encode(&corev1.ServiceList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceList"},
			})
		case prefix + "/api/v1/namespaces/default/services/example":
			_ = json.NewEncoder(w).Encode(&corev1.Service{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
				Spec:     corev1.ServiceSpec{Selector: map[string]string{"app": "example"}},
			})
		case prefix + "/api/v1/namespaces/default/pods":
			_ = json.NewEncoder(w).Encode(&corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items: []corev1.Pod{{
					ObjectMeta: metav1.ObjectMeta{Name: "example-pod"},
					Status:     corev1.PodStatus{Phase: corev1.PodRunning},
				}},
			})
		case podForwardPath, prefix + podForwardPath:
			if _, err := httpstream.Handshake(r, w, []string{portforward.PortForwardProtocolV1Name}); err != nil {
				return
			}
			conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, nil)
			if conn != nil {
				requestPath <- r.URL.Path
				<-conn.CloseChan()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	config := &rest.Config{Host: server.URL + prefix}
	clientset, err := kubernetes.NewForConfig(config)
	require.NoError(t, err)
	stop, err := ServiceForward(clientset, config, 0, 3000, "default", "example")
	require.NoError(t, err)
	require.NotNil(t, stop)
	defer close(stop)

	select {
	case got := <-requestPath:
		require.Equal(t, prefix+podForwardPath, got)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the port-forward request")
	}
}

func TestIsPortAvailable(t *testing.T) {
	type args struct {
		port int
	}
	tests := []struct {
		name             string
		args             args
		nodePortServices []corev1.Service
		portsToOpen      []int
		want             bool
		wantErr          bool
	}{
		{
			name: "port is available",
			args: args{
				port: 41125,
			},
			nodePortServices: []corev1.Service{},
			portsToOpen:      []int{},
			want:             true,
			wantErr:          false,
		},
		{
			name: "port is not available due to nodeport service",
			args: args{
				port: 41125,
			},
			nodePortServices: []corev1.Service{
				{
					Spec: corev1.ServiceSpec{
						Type: corev1.ServiceTypeNodePort,
						Ports: []corev1.ServicePort{
							{
								NodePort: 41125,
							},
						},
					},
				},
			},
			portsToOpen: []int{},
			want:        false,
			wantErr:     false,
		},
		{
			name: "port is not available because it's open on the host",
			args: args{
				port: 41125,
			},
			nodePortServices: []corev1.Service{},
			portsToOpen:      []int{41125},
			want:             false,
			wantErr:          false,
		},
		{
			name: "port is available because it does not conflict with nodeport services or open ports on the host",
			args: args{
				port: 41125,
			},
			nodePortServices: []corev1.Service{
				{
					Spec: corev1.ServiceSpec{
						Type: corev1.ServiceTypeNodePort,
						Ports: []corev1.ServicePort{
							{
								NodePort: 41126,
							},
						},
					},
				},
			},
			portsToOpen: []int{41127},
			want:        true,
			wantErr:     false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, port := range tt.portsToOpen {
				listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
				require.NoError(t, err)
				defer listener.Close()
			}

			clientset := fake.NewSimpleClientset(&corev1.ServiceList{
				Items: tt.nodePortServices,
			})

			got, err := IsPortAvailable(clientset, tt.args.port)
			if (err != nil) != tt.wantErr {
				t.Errorf("IsPortAvailable() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("IsPortAvailable() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFindFreePort(t *testing.T) {
	tests := []struct {
		name             string
		nodePortServices []corev1.Service
		portsToOpen      []int
		wantErr          bool
	}{
		{
			name:             "basic - no conflicts",
			nodePortServices: []corev1.Service{},
			portsToOpen:      []int{},
			wantErr:          false,
		},
		{
			name: "with nodeport services",
			nodePortServices: []corev1.Service{
				{
					Spec: corev1.ServiceSpec{
						Type: corev1.ServiceTypeNodePort,
						Ports: []corev1.ServicePort{
							{
								NodePort: 41125,
							},
						},
					},
				},
			},
			portsToOpen: []int{},
			wantErr:     false,
		},
		{
			name:             "with open ports",
			nodePortServices: []corev1.Service{},
			portsToOpen:      []int{41126, 41127},
			wantErr:          false,
		},
		{
			name: "with nodeport services and open ports",
			nodePortServices: []corev1.Service{
				{
					Spec: corev1.ServiceSpec{
						Type: corev1.ServiceTypeNodePort,
						Ports: []corev1.ServicePort{
							{
								NodePort: 41125,
							},
						},
					},
				},
			},
			portsToOpen: []int{41126, 41127},
			wantErr:     false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, port := range tt.portsToOpen {
				listener, err := net.Listen("tcp4", fmt.Sprintf(":%d", port))
				require.NoError(t, err)
				defer listener.Close()
			}

			clientset := fake.NewSimpleClientset(&corev1.ServiceList{
				Items: tt.nodePortServices,
			})

			got, err := FindFreePort(clientset)
			if (err != nil) != tt.wantErr {
				t.Errorf("FindFreePort() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			for _, port := range tt.portsToOpen {
				if got == port {
					t.Errorf("FindFreePort() = %v, port must not match an open port", got)
				}
			}

			for _, service := range tt.nodePortServices {
				for _, port := range service.Spec.Ports {
					if got == int(port.NodePort) {
						t.Errorf("FindFreePort() = %v, port must not match a nodeport service", got)
					}
				}
			}
		})
	}
}
