package resources

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/eryajf/dbx-plugin-k8s/internal/kube"
	"github.com/eryajf/dbx-plugin-k8s/internal/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

type nodeUsageTransport struct {
	instance string
	empty    bool
}

func (t nodeUsageTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	query := request.URL.Query().Get("query")
	if query == "" && request.Body != nil {
		raw, _ := io.ReadAll(request.Body)
		if values, err := url.ParseQuery(string(raw)); err == nil {
			query = values.Get("query")
		}
	}
	body := `{"status":"success","data":{"resultType":"vector","result":[]}}`
	if !t.empty && strings.Contains(query, "node_cpu_seconds_total") {
		body = `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"instance":"` + t.instance + `:9100"},"value":[1700000000,"1234.5"]}]}}`
	} else if !t.empty && strings.Contains(query, "node_memory_MemTotal_bytes") {
		body = `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"instance":"` + t.instance + `:9100"},"value":[1700000000,"268435456"]}]}}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
}

func nodeListForTest(t *testing.T, nodes ...*corev1.Node) *unstructured.UnstructuredList {
	t.Helper()
	list := &unstructured.UnstructuredList{}
	for _, node := range nodes {
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(node)
		if err != nil {
			t.Fatal(err)
		}
		list.Items = append(list.Items, unstructured.Unstructured{Object: object})
	}
	return list
}

func testNode(name, internalIP string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: internalIP}},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("15890m"),
				corev1.ResourceMemory: resource.MustParse("30Gi"),
				corev1.ResourcePods:   resource.MustParse("80"),
			},
		},
	}
}

func TestEnrichNodeMetricsAttachesUsageLimitsAndPodCounts(t *testing.T) {
	transport := nodeUsageTransport{instance: "10.137.154.144"}
	client, err := prometheus.NewClientWithRoundTripperAndHeaders("http://prometheus.test", transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	core := fake.NewSimpleClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "running", Namespace: "default"}, Spec: corev1.PodSpec{NodeName: "10.137.154.144"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pending", Namespace: "default"}, Spec: corev1.PodSpec{NodeName: "10.137.154.144"}, Status: corev1.PodStatus{Phase: corev1.PodPending}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "done", Namespace: "default"}, Spec: corev1.PodSpec{NodeName: "10.137.154.144"}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
	)
	c := &kube.Client{Core: core, Prometheus: client, PrometheusReachable: true}
	list := nodeListForTest(t, testNode("10.137.154.144", "10.137.154.144"))

	enrichNodeMetrics(context.Background(), c, list)

	metrics, ok := list.Items[0].Object["metrics"].(map[string]any)
	if !ok {
		t.Fatalf("node metrics not attached: %#v", list.Items[0].Object)
	}
	if metrics["cpuUsage"] != 1234.5 || metrics["memoryUsage"] != float64(268435456) {
		t.Fatalf("unexpected usage metrics: %#v", metrics)
	}
	if metrics["cpuLimit"] != float64(15890) || metrics["memoryLimit"] != float64(30*1024*1024*1024) || metrics["podsLimit"] != 80 {
		t.Fatalf("unexpected allocatable limits: %#v", metrics)
	}
	if metrics["pods"] != 2 {
		t.Fatalf("terminated pods must not be counted, metrics=%#v", metrics)
	}
}

func TestEnrichNodeMetricsResolvesNodeNameByInternalIP(t *testing.T) {
	transport := nodeUsageTransport{instance: "10.137.154.145"}
	client, err := prometheus.NewClientWithRoundTripperAndHeaders("http://prometheus.test", transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &kube.Client{Core: fake.NewSimpleClientset(), Prometheus: client, PrometheusReachable: true}
	list := nodeListForTest(t, testNode("cce-node-02", "10.137.154.145"))

	enrichNodeMetrics(context.Background(), c, list)

	metrics, ok := list.Items[0].Object["metrics"].(map[string]any)
	if !ok || metrics["cpuUsage"] != 1234.5 {
		t.Fatalf("expected usage mapped through InternalIP, got %#v", list.Items[0].Object["metrics"])
	}
}

func TestEnrichNodeMetricsSkipsNodesWithoutSamples(t *testing.T) {
	client, err := prometheus.NewClientWithRoundTripperAndHeaders("http://prometheus.test", nodeUsageTransport{instance: "10.137.154.144", empty: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &kube.Client{Core: fake.NewSimpleClientset(), Prometheus: client, PrometheusReachable: true}
	list := nodeListForTest(t, testNode("10.137.154.108", "10.137.154.108"))

	enrichNodeMetrics(context.Background(), c, list)

	if _, exists := list.Items[0].Object["metrics"]; exists {
		t.Fatalf("node without samples must not receive placeholder metrics: %#v", list.Items[0].Object["metrics"])
	}
}
