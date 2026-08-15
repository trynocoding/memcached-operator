/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"reflect"
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	cachev1alpha1 "github.com/example/memcached-operator/api/v1alpha1"
	"github.com/example/memcached-operator/internal/telemetry"
)

// MemcachedReconciler reconciles a Memcached object
type MemcachedReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	Observability telemetry.ReconcileObserver
}

// NewMemcachedReconciler assembles the controller's dependencies once at the
// composition boundary. Reconcile itself does not need a nil fallback or
// knowledge of how the observation implementation is constructed.
func NewMemcachedReconciler(k8sClient client.Client, scheme *runtime.Scheme, observability telemetry.ReconcileObserver) *MemcachedReconciler {
	if observability == nil {
		observability = telemetry.New(nil, nil)
	}
	return &MemcachedReconciler{
		Client:        k8sClient,
		Scheme:        scheme,
		Observability: observability,
	}
}

// +kubebuilder:rbac:groups=cache.example.com,resources=memcacheds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cache.example.com,resources=memcacheds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=cache.example.com,resources=memcacheds/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch

// Reconcile moves the Deployment and status.nodes toward the state requested
// by the Memcached custom resource.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.21.0/pkg/reconcile
func (r *MemcachedReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, reconcileErr error) {
	log := logf.FromContext(ctx)
	ctx, observation := r.Observability.StartReconcile(ctx, req.Namespace, req.Name)
	defer func() { observation.End(reconcileErr) }()

	memcached := &cachev1alpha1.Memcached{}
	err := r.Get(ctx, req.NamespacedName, memcached)
	if err != nil {
		if apierrors.IsNotFound(err) {
			observation.MemcachedNotFound()
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	observation.SetRequestedReplicas(memcached.Spec.Size)

	deployment := &appsv1.Deployment{}
	deploymentName := types.NamespacedName{Name: memcached.Name, Namespace: memcached.Namespace}
	err = r.Get(ctx, deploymentName, deployment)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}

		deployment = deploymentForMemcached(memcached)
		if err := ctrl.SetControllerReference(memcached, deployment, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}

		err = r.Create(ctx, deployment)
		if err != nil {
			return ctrl.Result{}, err
		}
		observation.DeploymentCreated()
		log.Info("created Memcached deployment", "deployment", deploymentName)
		return ctrl.Result{Requeue: true}, nil
	}

	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != memcached.Spec.Size {
		deployment.Spec.Replicas = ptr.To(memcached.Spec.Size)
		err = r.Update(ctx, deployment)
		if err != nil {
			return ctrl.Result{}, err
		}
		observation.DeploymentScaled(memcached.Spec.Size)
		log.Info("updated Memcached deployment size", "size", memcached.Spec.Size)
	}

	pods := &corev1.PodList{}
	err = r.List(ctx, pods,
		client.InNamespace(memcached.Namespace),
		client.MatchingLabels(labelsForMemcached(memcached.Name)),
	)
	if err != nil {
		return ctrl.Result{}, err
	}

	podNames := getPodNames(pods.Items)
	if !reflect.DeepEqual(podNames, memcached.Status.Nodes) {
		memcached.Status.Nodes = podNames
		err = r.Status().Update(ctx, memcached)
		if err != nil {
			return ctrl.Result{}, err
		}
		observation.StatusNodesUpdated(len(podNames))
	}

	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

func deploymentForMemcached(memcached *cachev1alpha1.Memcached) *appsv1.Deployment {
	labels := labelsForMemcached(memcached.Name)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      memcached.Name,
			Namespace: memcached.Namespace,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(memcached.Spec.Size),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:    "memcached",
					Image:   "memcached:1.6.38-alpine",
					Command: []string{"memcached", "-m", "64", "-o", "modern", "-v"},
					Ports: []corev1.ContainerPort{{
						Name:          "memcached",
						ContainerPort: 11211,
					}},
				}}},
			},
		},
	}
}

func labelsForMemcached(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "memcached",
		"app.kubernetes.io/instance":   name,
		"app.kubernetes.io/managed-by": "memcached-operator",
	}
}

func getPodNames(pods []corev1.Pod) []string {
	names := make([]string, 0, len(pods))
	for _, pod := range pods {
		names = append(names, pod.Name)
	}
	sort.Strings(names)
	return names
}

// SetupWithManager sets up the controller with the Manager.
func (r *MemcachedReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&cachev1alpha1.Memcached{}).
		Owns(&appsv1.Deployment{}).
		Named("memcached").
		Complete(r)
}
