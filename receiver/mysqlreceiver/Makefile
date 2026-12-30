include ../../Makefile.Common

# The integration tests start many MySQL containers and can exceed the shared 360s timeout.
GOTEST_INTEGRATION_OPT=$(GOTEST_RACE_OPT) -timeout 600s -parallel 4 -skip Sudo
