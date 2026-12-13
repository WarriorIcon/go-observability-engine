# Optional GCP host replacement test

**Validation status.** Terraform configuration validation passed. An end-to-end VM replacement remains unverified. Local commands and CI never call Terraform. The [managed service proposal](../../docs/google-cloud.md) is a separate design.

The test measures how long one planned VM replacement takes and which data survives. The application and monitoring share the outage. Record the revision, region, expected cost ceiling, operator and cleanup time. A planned drain on a surviving disk leaves abrupt host loss, backup restoration, zone loss and high availability untested.

**Budget first.** [Estimate costs](https://cloud.google.com/products/calculator) for an e2-standard-4, two 30 GiB balanced disks, ephemeral IPv4 and outbound traffic. [The two-hour stop timer](https://cloud.google.com/compute/docs/instances/limit-vm-runtime) applies to **each VM start**. Storage remains billable. Run the 3,000-request demonstration once, stay below 10,000 events including heartbeats, and tear down promptly. Keep load experiments local.

## Prepare

Use Bash with Terraform 1.13.x and gcloud in an isolated, billing-enabled project. Enable Compute Engine, IAM, OS Login and IAP. Use your own authorized gcloud identity and Terraform application default credentials. The operator needs permissions to manage the resources in [main.tf](main.tf), attach the new service account and use [IAP TCP forwarding](https://cloud.google.com/iap/docs/using-tcp-forwarding) with [OS Admin Login](https://cloud.google.com/compute/docs/oslogin/set-up-oslogin).

The VM account receives no project roles. Public images, Go modules and Ubuntu packages use outbound internet access. The dedicated VPC permits inbound SSH from IAP only. The customer API stays on loopback. Keep state, saved plans, temporary passwords and raw reports private.

Run locally from `zarf/gcp`. The initial provider download needs internet access. Validation needs no Google credentials.

```bash
terraform init -backend=false
terraform fmt -check
terraform validate
```

## Provision and initialize once

The following steps create billable resources. Use a single operator and keep the same local state directory through teardown.

```bash
export TF_VAR_project_id=YOUR_DEDICATED_PROJECT
export TF_VAR_zone=us-central1-a
iap=(--project="$TF_VAR_project_id" --zone="$TF_VAR_zone" --tunnel-through-iap)
terraform init
terraform plan -out=create.tfplan
terraform show create.tfplan
```

Confirm there is a reviewed local Git commit to deploy before provisioning. After reviewing the plan, create the stack and inspect both attachments. Require `autoDelete: false` for `goobs-data`. Stop if any existing resources would change.

```bash
terraform apply create.tfplan
gcloud compute instances describe goobs --project="$TF_VAR_project_id" \
  --zone="$TF_VAR_zone" --format='yaml(disks)'
# Package the reviewed commit only. Local edits and generated credentials stay behind.
git -C ../.. archive --format=tar.gz HEAD -- .dockerignore go.mod go.sum cmd internal integration \
  zarf/docker zarf/compose zarf/scripts zarf/gcp/{host.sh,initialize.sh,startup.sh,volumes.yaml} > goobs.tgz
tar tzf goobs.tgz
gcloud compute scp "${iap[@]}" goobs.tgz goobs:goobs.tgz
gcloud compute ssh "${iap[@]}" goobs
```

On the **first VM only**, expect startup to refuse the blank disk. Confirm the 30 GiB device has no partitions, signatures or mounts. Run the following in the SSH session. Initialization requires typed confirmation and writes a new ext4 filesystem. **Never run it on replacement.**

```bash
mkdir launch
tar xzf goobs.tgz -C launch
lsblk -f /dev/disk/by-id/google-goobs-data
sudo bash launch/zarf/gcp/initialize.sh
host=/srv/goobs/lab/zarf/gcp/host.sh
sudo bash "$host" before
```

### Verify process identity on both hosts

Keep privileged disk and Docker operations in the host helpers. [The VM runtime settings](../scripts/vm-runtime.sh) override the caller's UID and GID so the Go containers run as `65532:65532`. The traffic generator and verifier share this identity. New and retained reports and sender ledgers must be writable by that user. Keep settings private and retain the database directories' own permissions.

Run in the SSH session after `before`, then repeat on the new VM after startup.

```bash
for service in url-shortener-alpha url-shortener-beta logapi; do
  id=$(sudo docker ps -q --filter label=com.docker.compose.project=goobs-demo \
    --filter "label=com.docker.compose.service=$service")
  sudo docker inspect --format '{{.Name}} {{.Config.User}}' "$id"
done
sudo stat -c '%u:%g %a %n' /srv/goobs/lab/.lab/demo/reports
```

Stop on an absent service, unexpected identity or failed report write. The `before` and `after` steps exercise actual writes. Avoid printing full container inspections or resolved Compose settings.

The retained disk holds four [data directories](volumes.yaml), the selected source files, generated demo credentials and evidence. Docker rebuilds from the same source and pinned base images on each host. Ubuntu packages and the boot image family can advance. Use `host.sh` throughout so the storage override is always loaded. Database image entrypoints initialize empty data directories on first use. Startup checks the disk label, mount, UUID and retained paths before launching Compose.

To inspect the dashboard, use `sudo bash "$host" credentials` privately. In another local terminal with the same IAP variables, run `gcloud compute ssh "${iap[@]}" goobs -- -NL 127.0.0.1:28080:127.0.0.1:18080`. Open [Alpha](http://127.0.0.1:28080/projects/alpha/incident?service=shortener) or use the printed historical path on this port.

### Measure from outside the VM

Use a separate client on the operator's machine and one monotonic clock. The following measurements are manual. The supplied Terraform and host scripts cannot observe the VM while it is gone.

1. Before draining, verify both probes. Record the last good response and start time of the drain. Try each probe every five seconds with a bounded timeout until both recover. Log UTC timestamps, elapsed time, timeouts and failures outside the retained disk. Re-establish IAP access when the replacement is reachable. Record the first successful SSH connection separately.
2. **Redirect.** Through SSH, repeat the [original link check](host.sh) against the current Alpha container IP. Read the saved code from `/srv/goobs/code` privately. Require a 307 with the original destination. Do not follow the redirect. The VM keeps shortener ports private.
3. **Report.** Reopen the customer API tunnel. Query each project's authenticated live incident endpoint. Require a full window after the new containers started, current counters and logs, a passing database probe and no partial flag. Use the [same checks as readiness](../../integration/smoke_test.go). A successful health endpoint alone cannot establish this.
4. Record the first observed success of each probe relative to drain start, plus the interval from last failure to first success. The observed recovery times include SSH reconnect and polling delay. A probe failure during a broken tunnel gives no evidence about the underlying service. Mark blind intervals and timeouts explicitly. Exclude observer traffic from the original run's ID set.

## Replace the host

Prepare the replacement locally. Review the disk's attachment and deletion rule again. Expect exactly one destroy and one create for `google_compute_instance.lab`. Reject any change to the data disk.

```bash
terraform plan -replace=google_compute_instance.lab -out=replace.tfplan
terraform show replace.tfplan
```

In the SSH session, run `sudo bash "$host" drain`. It stops both producers, checks clean exits, stops Compose and syncs writes. If it fails, investigate before replacing the VM. Close the tunnel and exit SSH. Keep the observer running locally. Apply the reviewed plan, then reconnect the probes as soon as SSH accepts connections.

```bash
terraform apply replace.tfplan
gcloud compute ssh "${iap[@]}" goobs
```

On the replacement VM, allow several minutes for package installation, image builds and a fresh minute of telemetry. Check the startup log before verifying. A failed mount or missing credentials require investigation. Leave the disk intact.

```bash
sudo journalctl -u google-startup-scripts.service -b --no-pager -n 30
host=/srv/goobs/lab/zarf/gcp/host.sh
sudo bash "$host" after
sudo diff -u /srv/goobs/{before,after}.json
```

Expect changes in live counters and verification time. Compare the original minute, historical metrics, event IDs reconciled against the saved client report, and per-project delivery counts. The checks also validate the original redirect, denied cross-project reads and fresh test writes. The host records `stopped-at` before draining, `workload-ready-at` when both shorteners pass readiness, and `ready-at` after telemetry has warmed up. The two differences printed by `after` use the hosts' wall clocks. Check clock synchronization. Compare those estimates to the external probes. The readiness verifier waits at least 85 seconds from the latest shortener start for its baseline, full minute of samples and live delay.

For each project, reconcile the 1,500 expected access IDs with stored IDs after drain. Record missing IDs, unexpected copies and any previously confirmed writes that disappeared. Compare the saved link independently of log delivery. If testing writes during an outage, use a separate client ledger and classify timed-out writes as uncertain until checked. This exercise alone cannot establish a general data-loss guarantee. Record actual billed cost after cleanup and save only sanitized measurements.

## Tear down the deployment

Run `sudo bash "$host" drain` and exit SSH. Only when ready to discard **all** stored data, temporarily change `prevent_destroy = true` to `false` for `google_compute_disk.data` in the local configuration. Keep the disk resource declared. [Terraform's guard](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle#prevent_destroy) applies while the configuration is present.

```bash
terraform plan -destroy -out=remove.tfplan
terraform show remove.tfplan
```

Confirm the listed resources belong exclusively to this deployment, including the retained disk. Run `terraform apply remove.tfplan`, restore the guard, and confirm `terraform state list` is empty. Inspect Compute Engine instances, disks, external IPs and billing in the selected project. A stopped VM alone leaves resources behind.
