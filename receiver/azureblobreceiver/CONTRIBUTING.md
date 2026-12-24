# Testing coordination against Azure

The integration test requires a dedicated Event Hub with at least two partitions, an unused
consumer group, and an Azure Storage account. The Event Hub connection string must include
`EntityPath` and allow sending and receiving. The storage connection string must allow creating
and deleting containers. The test creates two temporary containers, uploads and deletes test
blobs, and publishes notifications; do not point it at a production Event Hub.

Set `AZUREBLOB_TEST_EVENT_HUB_CONNECTION_STRING`, `AZUREBLOB_TEST_STORAGE_CONNECTION_STRING`,
and `AZUREBLOB_TEST_CONSUMER_GROUP`, then run from this module:

```sh
go test -tags=integration -run '^TestEventHubCoordinationIntegration$' -count=1 -timeout=10m
```

The test starts two receivers, checks balanced ownership and checkpoint progress, stops one receiver,
checks takeover, then restarts the remaining receiver to verify checkpoint recovery. Without these
environment variables the test is skipped.
