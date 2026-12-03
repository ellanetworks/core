---
description: Step-by-step instructions to carry emergency calls in Ella Core.
---

# Enable Emergency Calls

This guide lets phones on your network make emergency calls over 4G and 5G, through an IMS that delivers them to a PSAP.

## Prerequisites

- **Voice**: voice enabled, as in [Enable Voice](enable_voice.md).
- **IMS**: an IMS that routes emergency calls to a PSAP, such as Ella IMS.

## 1. Create the emergency data network

Go to the **Networking** page and open the **Data Networks** tab.

Click **Create**, enter `sos` as the **Name**, set the IP pool, set **Emergency calls** to **Phones with a SIM**, and click **Create**.

## 2. Serve it on a slice

Open the `sos` data network, and in **Slices**, select one slice and click **Serve on slice**.

## 3. Re-attach the phones

Restart the phones, or turn airplane mode on and off, so that they learn the network supports emergency calls.
