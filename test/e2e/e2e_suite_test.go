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
	"fmt"
	"os"
	"os/exec"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/example/memcached-operator/test/utils"
)

// projectImage is built from the current checkout and loaded into the isolated
// Kind cluster.  A non-latest tag plus imagePullPolicy=IfNotPresent makes Kind
// use the image in its node image store instead of trying to pull it.
var projectImage = envOrDefault("E2E_IMAGE", "memcached-operator:e2e")

// TestE2E runs the end-to-end suite against the isolated Kind cluster created
// by run.sh. The suite builds and loads the manager image from this checkout.
func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting memcached-operator end-to-end test suite\n")
	RunSpecs(t, "Memcached Operator E2E Suite")
}

var _ = BeforeSuite(func() {
	if os.Getenv("E2E_SKIP_IMAGE_BUILD") != "true" {
		By("building the manager image from the current checkout")
		cmd := exec.Command("make", "docker-build", fmt.Sprintf("IMG=%s", projectImage))
		_, err := utils.Run(cmd)
		ExpectWithOffset(1, err).NotTo(HaveOccurred(), "failed to build the manager image")
	}

	By("loading the manager image into the Kind cluster")
	err := utils.LoadImageToKindClusterWithName(projectImage)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "failed to load the manager image into Kind")
})

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
