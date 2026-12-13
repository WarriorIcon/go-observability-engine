# Optional GCP host replacement test

**Validation status.** Terraform configuration validation passed. An end-to-end VM replacement remains unverified. Local commands and CI never call Terraform.

The test measures how long one planned VM replacement takes and which data survives. The application and monitoring share the outage. Disk loss, backup restoration and high availability remain untested.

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

The retained disk holds four [data directories](volumes.yaml), the selected source files, generated demo credentials and evidence. Docker rebuilds from the same source and pinned base images on each host. Ubuntu packages and the boot image family can advance. Use `host.sh` throughout so the storage override is always loaded. Database image entrypoints initialize empty data directories on first use. Startup checks the disk label, mount, UUID and retained paths before launching Compose.

To inspect the dashboard, use `sudo bash "$host" credentials` privately. In another local terminal with the same IAP variables, run `gcloud compute ssh "${iap[@]}" goobs -- -NL 127.0.0.1:28080:127.0.0.1:18080`. Open [Alpha](http://127.0.0.1:28080/projects/alpha/incident?service=shortener) or use the printed historical path on this port.

## Replace the host

Prepare the replacement locally. Review the disk's attachment and deletion rule again. Expect exactly one destroy and one create for `google_compute_instance.lab`. Reject any change to the data disk.

```bash
terraform plan -replace=google_compute_instance.lab -out=replace.tfplan
terraform show replace.tfplan
```

In the SSH session, run `sudo bash "$host" drain`. It stops both producers, checks clean exits, stops Compose and syncs writes. If it fails, investigate before replacing the VM. Close the tunnel and exit SSH. Apply the reviewed plan locally.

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

Expect changes in live counters and verification time. Compare the original minute, historical metrics, event IDs reconciled against the saved client report, and per-project delivery counts. The checks also validate the original redirect, denied cross-project reads and fresh test writes. The reported interruption includes clean shutdown through telemetry readiness. Save only sanitized measurements before teardown.

## Tear down the deployment

Run `sudo bash "$host" drain` and exit SSH. Only when ready to discard **all** stored data, temporarily change `prevent_destroy = true` to `false` for `google_compute_disk.data` in the local configuration. Keep the disk resource declared. [Terraform's guard](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle#prevent_destroy) applies while the configuration is present.

```bash
terraform plan -destroy -out=remove.tfplan
terraform show remove.tfplan
```

Confirm the listed resources belong exclusively to this deployment, including the retained disk. Run `terraform apply remove.tfplan`, restore the guard, and confirm `terraform state list` is empty. Inspect Compute Engine instances, disks, external IPs and billing in the selected project. A stopped VM alone leaves resources behind.
