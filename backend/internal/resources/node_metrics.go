package resources

import (
	"context"
	"time"

	"github.com/eryajf/dbx-plugin-k8s/internal/kube"
	"github.com/eryajf/dbx-plugin-k8s/internal/prometheus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const nodeUsageQueryTimeout = 5 * time.Second

// enrichNodeMetrics attaches the usage metrics expected by the node list and
// node detail summary. Enrichment is best-effort: when Prometheus has no
// samples for a node the item keeps its original shape so the UI shows a dash
// instead of a misleading zero.
func enrichNodeMetrics(ctx context.Context, c *kube.Client, list *unstructured.UnstructuredList) {
	if c == nil || list == nil || len(list.Items) == 0 {
		return
	}
	usage := map[string]prometheus.NodeUsage{}
	if c.Prometheus != nil && c.PrometheusReachable {
		queryCtx, cancel := context.WithTimeout(ctx, nodeUsageQueryTimeout)
		if current, err := c.Prometheus.GetNodeUsage(queryCtx); err == nil {
			usage = current
		}
		cancel()
	}
	if len(usage) == 0 {
		return
	}
	podCounts := map[string]int{}
	if c.Core != nil {
		if pods, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{}); err == nil {
			for i := range pods.Items {
				pod := &pods.Items[i]
				if pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
					continue
				}
				podCounts[pod.Spec.NodeName]++
			}
		}
	}
	for i := range list.Items {
		item := &list.Items[i]
		var node corev1.Node
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &node); err != nil {
			continue
		}
		current, ok := lookupNodeUsage(usage, &node)
		if !ok {
			continue
		}
		metrics := map[string]any{
			"cpuUsage":    current.CPU,
			"memoryUsage": current.Memory,
			"pods":        podCounts[node.Name],
		}
		if quantity, exists := node.Status.Allocatable[corev1.ResourceCPU]; exists {
			metrics["cpuLimit"] = float64(quantity.MilliValue())
		}
		if quantity, exists := node.Status.Allocatable[corev1.ResourceMemory]; exists {
			metrics["memoryLimit"] = float64(quantity.Value())
		}
		if quantity, exists := node.Status.Allocatable[corev1.ResourcePods]; exists {
			metrics["podsLimit"] = int(quantity.Value())
		}
		item.Object["metrics"] = metrics
	}
}

func lookupNodeUsage(usage map[string]prometheus.NodeUsage, node *corev1.Node) (prometheus.NodeUsage, bool) {
	if current, ok := usage[node.Name]; ok {
		return current, true
	}
	for _, address := range node.Status.Addresses {
		if address.Type != corev1.NodeInternalIP || address.Address == "" {
			continue
		}
		if current, ok := usage[address.Address]; ok {
			return current, true
		}
	}
	return prometheus.NodeUsage{}, false
}
