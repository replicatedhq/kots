import { test, expect, Page, Expect } from '@playwright/test';
import * as constants from './constants';
import {
  login,
  uploadLicense,
  downloadAirgapBundle,
  airgapInstall,
  airgapInstallErrorMessage,
  appIsReady,
  airgapUpdate,
  airgapUpdateErrorMessage,
} from '../shared';

test('range kots version', async ({ page }) => {
  test.setTimeout(30 * 60 * 1000); // 30 minutes; the three airgap bundle transfers plus a 6 minute update wait can exceed 20 on a slow runner

  await login(page);
  await uploadLicense(page, expect);
  await validateAirgapInstallRestrictive(page, expect);
  await validateAirgapInstallPermissive(page, expect);
  await validateAirgapUpdateRestrictive(page, expect);
});

const validateAirgapInstallRestrictive = async (page: Page, expect: Expect) => {
  await downloadAirgapBundle(
    constants.CUSTOMER_ID,
    constants.VENDOR_RESTRICTIVE_CHANNEL_SEQUENCE,
    constants.DOWNLOAD_PORTAL_BASE64_PASSWORD,
    '/tmp/app.airgap'
  );

  // This upload is expected to be rejected before pushing images; use a stable
  // registry endpoint so a ttl.sh outage cannot mask the version error.
  await airgapInstall(page, expect, 'registry.k8s.io', 'admin', 'password', 'test', '/tmp/app.airgap', 15 * 1000); // 15 seconds (should fail quickly)

  const errorMessage = airgapInstallErrorMessage(page);
  await expect(errorMessage).toContainText("requires");
  await expect(errorMessage).toContainText("Install KOTS");
  await expect(errorMessage).toContainText(constants.RESTRICTIVE_TARGET_KOTS_VERSION);
};

const validateAirgapInstallPermissive = async (page: Page, expect: Expect) => {
  await downloadAirgapBundle(
    constants.CUSTOMER_ID,
    constants.VENDOR_PERMISSIVE_CHANNEL_SEQUENCE,
    constants.DOWNLOAD_PORTAL_BASE64_PASSWORD,
    '/tmp/app.airgap'
  );

  await airgapInstall(page, expect, 'ttl.sh', 'admin', 'password', 'test', '/tmp/app.airgap');

  await appIsReady(page, expect);
};

const validateAirgapUpdateRestrictive = async (page: Page, expect: Expect) => {
  await downloadAirgapBundle(
    constants.CUSTOMER_ID,
    constants.VENDOR_RESTRICTIVE_CHANNEL_SEQUENCE,
    constants.DOWNLOAD_PORTAL_BASE64_PASSWORD,
    '/tmp/app.airgap'
  );

  await page.getByTestId("console-subnav").getByRole("link", { name: "Version history" }).click();

  const footer = page.getByTestId("footer");
  await expect(footer).toContainText(`${constants.PERMISSIVE_TARGET_KOTS_VERSION} available.`);

  await airgapUpdate(page, expect, '/tmp/app.airgap');

  const errorMessage = airgapUpdateErrorMessage(page);
  // The ~33MB resumable upload behind airgapUpdate can take minutes on slow
  // CI runner networks (observed 2026-12-22, when the 5s default expired with
  // the upload still in flight); 6 minutes matches the target-kots-version fix.
  await expect(errorMessage).toContainText("requires", { timeout: 6 * 60 * 1000 }); // 6 minutes
  await expect(errorMessage).toContainText("Upgrade KOTS", { timeout: 6 * 60 * 1000 });
  await expect(errorMessage).toContainText(constants.RESTRICTIVE_TARGET_KOTS_VERSION, { timeout: 6 * 60 * 1000 });
};
