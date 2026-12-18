// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ironcore_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestIroncoreProvider(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Ironcore Provider Suite")
}
