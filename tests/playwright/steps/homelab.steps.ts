import { createHmac } from "node:crypto";
import { expect } from "@playwright/test";
import { createBdd } from "playwright-bdd";

const { Given, When, Then } = createBdd();

// receiver is the homelab webhook route support/serve.sh starts, and its fictional secret.
const receiver = "http://127.0.0.1:7712/webhooks/fixture";
const secret = "fixture-only-not-a-secret";

// deliver posts an alert for title; signed with the V2 header unless legacy, then only with the V1 header.
async function deliver(severity: string, title: string, legacy = false): Promise<number> {
  const body = JSON.stringify({ severity, title, service: "fixture", dedupe_key: "fixture:" + title });
  const ts = String(Math.floor(Date.now() / 1000));
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (legacy) {
    headers["X-Webhook-Signature"] = createHmac("sha256", secret).update(body).digest("hex");
  } else {
    headers["X-Webhook-Signature-V2"] = createHmac("sha256", secret).update(`${ts}.${body}`).digest("hex");
    headers["X-Webhook-Timestamp"] = ts;
  }
  const resp = await fetch(receiver, { method: "POST", headers, body });
  return resp.status;
}

let lastStatus = 0;

Given("the homelab receives a signed {string} alert {string}", async ({}, severity: string, title: string) => {
  expect(await deliver(severity, title)).toBe(202);
});

When("a {string} alert {string} arrives signed only with the old header", async ({}, severity: string, title: string) => {
  lastStatus = await deliver(severity, title, true);
});

Then("the receiver refuses it with {int}", async ({}, status: number) => {
  expect(lastStatus).toBe(status);
});

Then("the incident {string} shows {string} and {string}", async ({ page }, title: string, a: string, b: string) => {
  const card = page.locator("article[data-alert]", { hasText: title });
  await expect(card).toContainText(a);
  await expect(card).toContainText(b);
});
