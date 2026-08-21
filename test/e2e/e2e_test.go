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

package e2e

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/example/memcached-operator/test/utils"
)

const (
	managerNamespace  = "memcached-operator-system"
	workloadNamespace = "memcached-operator-e2e"
	managerDeployment = "memcached-operator-controller-manager"
)

// The installation is shared and expensive, so the container is Ordered and
// Serial. Each business spec still creates its own CR and performs its own
// cleanup; ContinueOnFailure lets independent scenarios run after a failure.
var _ = Describe("Memcached Operator", Ordered, Serial, ContinueOnFailure, func() {
	BeforeAll(func() {
		By("creating the manager namespace with the restricted Pod Security profile")
		_, err := runKubectl("create", "namespace", managerNamespace)
		Expect(err).NotTo(HaveOccurred())
		_, err = runKubectl(
			"label", "namespace", managerNamespace,
			"pod-security.kubernetes.io/enforce=restricted",
			"--overwrite",
		)
		Expect(err).NotTo(HaveOccurred())

		By("installing the CRD, RBAC, and controller manager")
		_, err = runKubectl("apply", "-k", "config/default")
		Expect(err).NotTo(HaveOccurred())

		By("using the image loaded into Kind instead of pulling from a registry")
		_, err = runKubectl(
			"-n", managerNamespace,
			"set", "image", "deployment/"+managerDeployment,
			"manager="+projectImage,
		)
		Expect(err).NotTo(HaveOccurred())
		_, err = runKubectl(
			"-n", managerNamespace,
			"patch", "deployment", managerDeployment,
			"--type=strategic",
			"-p", `{"spec":{"template":{"spec":{"containers":[{"name":"manager","imagePullPolicy":"IfNotPresent"}]}}}}`,
		)
		Expect(err).NotTo(HaveOccurred())

		By("creating an isolated namespace for operand resources")
		_, err = runKubectl("create", "namespace", workloadNamespace)
		Expect(err).NotTo(HaveOccurred())
		_, err = runKubectl(
			"label", "namespace", workloadNamespace,
			"pod-security.kubernetes.io/enforce=baseline",
			"--overwrite",
		)
		Expect(err).NotTo(HaveOccurred())
	})

	AfterAll(func() {
		By("removing the operand namespace")
		_, _ = runKubectl("delete", "namespace", workloadNamespace, "--ignore-not-found", "--wait=false")

		By("removing the operator installation")
		_, _ = runKubectl("delete", "-k", "config/default", "--ignore-not-found", "--wait=false")
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}

		By("collecting controller logs after a failed spec")
		printDiagnostic("controller logs", "-n", managerNamespace, "logs", "deployment/"+managerDeployment,
			"--all-containers", "--tail=200")
		printDiagnostic("manager events", "-n", managerNamespace, "get", "events", "--sort-by=.lastTimestamp")
		printDiagnostic("workload objects", "-n", workloadNamespace, "get", "memcached,deploy,pod", "-o", "wide")
		printDiagnostic("workload events", "-n", workloadNamespace, "get", "events", "--sort-by=.lastTimestamp")
	})

	SetDefaultEventuallyTimeout(3 * time.Minute)
	SetDefaultEventuallyPollingInterval(time.Second)

	It("starts a ready controller manager", Label("smoke"), func(_ SpecContext) {
		By("waiting for the controller Deployment to become Available")
		Eventually(func(g Gomega) {
			output, err := runKubectl(
				"-n", managerNamespace,
				"get", "deployment", managerDeployment,
				"-o", "jsonpath={.status.availableReplicas}",
			)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(output)).To(Equal("1"))
		}).Should(Succeed())
	}, SpecTimeout(4*time.Minute))

	It("creates an owned Deployment, reports Pods, scales, and cascades deletion",
		Label("reconcile", "lifecycle"), func(_ SpecContext) {
			const name = "memcached-lifecycle"
			createMemcached(name, 1)
			DeferCleanup(deleteMemcached, name)

			By("waiting for one available Memcached Pod and status.nodes convergence")
			waitForMemcachedReady(name, 1)
			expectControlledDeployment(name)

			By("changing spec.size from one to two")
			_, err := runKubectl(
				"-n", workloadNamespace,
				"patch", "memcached", name,
				"--type=merge", "-p", `{"spec":{"size":2}}`,
			)
			Expect(err).NotTo(HaveOccurred())
			waitForMemcachedReady(name, 2)

			By("deleting the CR and observing owner-reference garbage collection")
			deleteMemcached(name)
			Eventually(func(g Gomega) {
				output, err := runKubectl("-n", workloadNamespace, "get", "deployment", name)
				g.Expect(err).To(HaveOccurred())
				g.Expect(output).To(ContainSubstring("NotFound"))
			}).Should(Succeed())
		}, SpecTimeout(6*time.Minute))

	It("repairs replica drift in the managed Deployment", Label("reconcile", "resilience"), func(_ SpecContext) {
		const name = "memcached-drift"
		createMemcached(name, 2)
		DeferCleanup(deleteMemcached, name)
		waitForDeploymentReplicas(name, 2)

		By("simulating out-of-band drift by forcing replicas to one")
		output, err := runKubectl(
			"-n", workloadNamespace,
			"patch", "deployment", name,
			"--type=merge", "-p", `{"spec":{"replicas":1}}`,
			"-o", "jsonpath={.spec.replicas}",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(output)).To(Equal("1"))

		By("observing the controller restore the declared size")
		waitForMemcachedReady(name, 2)
	}, SpecTimeout(5*time.Minute))

	It("recreates a managed Deployment after it is deleted", Label("reconcile", "resilience"), func(_ SpecContext) {
		const name = "memcached-recreate"
		createMemcached(name, 1)
		DeferCleanup(deleteMemcached, name)
		waitForMemcachedReady(name, 1)

		oldUID, err := runKubectl(
			"-n", workloadNamespace, "get", "deployment", name,
			"-o", "jsonpath={.metadata.uid}",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(oldUID)).NotTo(BeEmpty())

		By("deleting the child Deployment")
		_, err = runKubectl("-n", workloadNamespace, "delete", "deployment", name, "--wait=true")
		Expect(err).NotTo(HaveOccurred())

		By("observing a new owned Deployment converge")
		Eventually(func(g Gomega) {
			newUID, getErr := runKubectl(
				"-n", workloadNamespace, "get", "deployment", name,
				"-o", "jsonpath={.metadata.uid}",
			)
			g.Expect(getErr).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(newUID)).NotTo(BeEmpty())
			g.Expect(strings.TrimSpace(newUID)).NotTo(Equal(strings.TrimSpace(oldUID)))
		}).Should(Succeed())
		waitForMemcachedReady(name, 1)
		expectControlledDeployment(name)
	}, SpecTimeout(5*time.Minute))
})

func runKubectl(args ...string) (string, error) {
	return utils.Run(exec.Command("kubectl", args...))
}

func createMemcached(name string, size int32) {
	By(fmt.Sprintf("creating Memcached %s with spec.size=%d", name, size))
	manifest := fmt.Sprintf(`apiVersion: cache.example.com/v1alpha1
kind: Memcached
metadata:
  name: %s
  namespace: %s
spec:
  size: %d
`, name, workloadNamespace, size)
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	_, err := utils.Run(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
}

func deleteMemcached(name string) {
	_, err := runKubectl(
		"-n", workloadNamespace,
		"delete", "memcached", name,
		"--ignore-not-found", "--wait=true", "--timeout=2m",
	)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
}

func waitForDeploymentReplicas(name string, replicas int) {
	EventuallyWithOffset(1, func(g Gomega) {
		output, err := runKubectl(
			"-n", workloadNamespace,
			"get", "deployment", name,
			"-o", "jsonpath={.spec.replicas}",
		)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(strings.TrimSpace(output)).To(Equal(strconv.Itoa(replicas)))
	}).Should(Succeed())
}

func waitForMemcachedReady(name string, replicas int) {
	want := strconv.Itoa(replicas)
	EventuallyWithOffset(1, func(g Gomega) {
		deployment, err := runKubectl(
			"-n", workloadNamespace,
			"get", "deployment", name,
			"-o", "jsonpath={.spec.replicas}:{.status.availableReplicas}",
		)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(strings.TrimSpace(deployment)).To(Equal(want + ":" + want))

		podOutput, err := runKubectl(
			"-n", workloadNamespace,
			"get", "pods",
			"-l", "app.kubernetes.io/instance="+name,
			"-o", "jsonpath={range .items[*]}{.metadata.name}{'\\n'}{end}",
		)
		g.Expect(err).NotTo(HaveOccurred())
		podNames := utils.GetNonEmptyLines(podOutput)
		sort.Strings(podNames)
		g.Expect(podNames).To(HaveLen(replicas))

		statusOutput, err := runKubectl(
			"-n", workloadNamespace,
			"get", "memcached", name,
			"-o", "json",
		)
		g.Expect(err).NotTo(HaveOccurred())
		var resource struct {
			Status struct {
				Nodes []string `json:"nodes"`
			} `json:"status"`
		}
		g.Expect(json.Unmarshal([]byte(statusOutput), &resource)).To(Succeed())
		sort.Strings(resource.Status.Nodes)
		g.Expect(resource.Status.Nodes).To(Equal(podNames))
	}).Should(Succeed())
}

func expectControlledDeployment(name string) {
	By("checking the child Deployment owner reference and operand image")
	output, err := runKubectl(
		"-n", workloadNamespace,
		"get", "deployment", name,
		"-o", "jsonpath={.metadata.ownerReferences[0].apiVersion}/{.metadata.ownerReferences[0].kind}/{.metadata.ownerReferences[0].name}/{.metadata.ownerReferences[0].controller}:{.spec.template.spec.containers[0].image}",
	)
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	ExpectWithOffset(1, strings.TrimSpace(output)).To(Equal(
		"cache.example.com/v1alpha1/Memcached/" + name + "/true:memcached:1.6.38-alpine",
	))
}

func printDiagnostic(title string, args ...string) {
	output, err := runKubectl(args...)
	if err != nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "%s unavailable: %v\n", title, err)
		return
	}
	_, _ = fmt.Fprintf(GinkgoWriter, "%s:\n%s\n", title, output)
}
