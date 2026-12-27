import {
  DEFAULT_BETA_LOCALE,
  DEFAULT_POLL_INTERVAL_MS,
  DEFAULT_TIMEOUT_MS,
  pollUntil,
  queryPath,
} from './asc-client.mjs';

const DIRECT_DISTRIBUTION_STATES = new Set([
  'BETA_APPROVED',
  'IN_BETA_TESTING',
  'READY_FOR_BETA_TESTING',
]);
const PENDING_REVIEW_STATES = new Set(['IN_BETA_REVIEW', 'WAITING_FOR_BETA_REVIEW']);
const TRANSIENT_BETA_STATES = new Set(['IN_EXPORT_COMPLIANCE_REVIEW', 'PROCESSING']);

export function parseBetaGroupNames(value) {
  const names = String(value ?? '').split(',').map((name) => name.trim()).filter(Boolean);
  return [...new Set(names)];
}

async function findBuild(client, { appId, version, buildNumber }) {
  const path = queryPath('/v1/builds', {
    'filter[app]': appId,
    'filter[version]': String(buildNumber),
    'filter[preReleaseVersion.version]': version,
    'filter[preReleaseVersion.platform]': 'IOS',
    'fields[builds]': 'version,processingState,uploadedDate,expired',
    sort: '-uploadedDate',
    limit: '200',
  });
  const builds = await client.listAll(path);
  if (builds.length > 1) throw new Error(`Found multiple ASC builds for ${version} (${buildNumber})`);
  return builds[0] ?? null;
}

export async function waitForValidBuild(client, options) {
  const { timeoutMs = DEFAULT_TIMEOUT_MS, pollIntervalMs = DEFAULT_POLL_INTERVAL_MS } = options;
  return pollUntil({
    timeoutMs,
    intervalMs: pollIntervalMs,
    timeoutMessage: `ASC build ${options.version} (${options.buildNumber}) did not become VALID within ${timeoutMs}ms`,
    tick: async () => {
      const build = await findBuild(client, options);
      if (!build) return undefined;
      const state = build.attributes?.processingState;
      if (state === 'VALID' && !build.attributes?.expired) return build;
      if (build.attributes?.expired || state === 'FAILED' || state === 'INVALID') {
        throw new Error(`ASC build ${build.id} is not distributable: ${build.attributes?.expired ? 'EXPIRED' : state}`);
      }
      if (state !== 'PROCESSING' && state !== 'VALID') {
        throw new Error(`ASC build ${build.id} returned unknown processing state ${String(state)}`);
      }
      return undefined;
    },
  });
}

export async function findExternalBetaGroups(client, appId, names) {
  const path = queryPath(`/v1/apps/${appId}/betaGroups`, {
    'fields[betaGroups]': 'name,isInternalGroup',
    limit: '200',
  });
  const groups = await client.listAll(path);
  return names.map((name) => {
    const sameName = groups.filter((group) => group.attributes?.name === name);
    const external = sameName.filter((group) => group.attributes?.isInternalGroup === false);
    if (external.length !== 1) {
      const reason = external.length > 1 ? 'ambiguous duplicate external groups' : 'no matching external group';
      throw new Error(`Cannot resolve beta group "${name}": ${reason}`);
    }
    return external[0];
  });
}

function buildResourcePost(type, buildId, attributes) {
  return {
    method: 'POST',
    body: {
      data: {
        type,
        ...(attributes ? { attributes } : {}),
        relationships: { build: { data: { type: 'builds', id: buildId } } },
      },
    },
  };
}

async function waitForActionableBetaDetail(client, buildId, timeoutMs, pollIntervalMs) {
  return pollUntil({
    timeoutMs,
    intervalMs: pollIntervalMs,
    timeoutMessage: `ASC build ${buildId} external beta state did not settle within ${timeoutMs}ms`,
    tick: async () => {
      const response = await client.request(queryPath(`/v1/builds/${buildId}/buildBetaDetail`, {
        'fields[buildBetaDetails]': 'autoNotifyEnabled,externalBuildState',
      }));
      const detail = response.data?.id ? response.data : null;
      const state = detail?.attributes?.externalBuildState;
      if (detail && !TRANSIENT_BETA_STATES.has(state)) return detail;
      return undefined;
    },
  });
}

export async function syncWhatToTest(client, buildId, { locale = DEFAULT_BETA_LOCALE, whatsNew = '' }) {
  if (!whatsNew) return 'not-configured';
  if (!locale.trim()) throw new Error('Beta localization locale cannot be empty');
  const path = queryPath(`/v1/builds/${buildId}/betaBuildLocalizations`, {
    'fields[betaBuildLocalizations]': 'locale,whatsNew',
    limit: '200',
  });
  const localizations = await client.listAll(path);
  const matches = localizations.filter((item) => item.attributes?.locale === locale);
  if (matches.length > 1) throw new Error(`Build ${buildId} has duplicate ${locale} beta localizations`);
  if (matches.length === 1) {
    if (matches[0].attributes?.whatsNew === whatsNew) return 'unchanged';
    await client.request(`/v1/betaBuildLocalizations/${matches[0].id}`, {
      method: 'PATCH',
      body: { data: { type: 'betaBuildLocalizations', id: matches[0].id, attributes: { whatsNew } } },
    });
    return 'updated';
  }
  await client.request(
    '/v1/betaBuildLocalizations',
    buildResourcePost('betaBuildLocalizations', buildId, { locale, whatsNew }),
  );
  return 'created';
}

async function groupHasBuild(client, groupId, buildId) {
  const relationships = await client.listAll(queryPath(`/v1/betaGroups/${groupId}/relationships/builds`, {
    limit: '200',
  }));
  return relationships.some((item) => item.type === 'builds' && item.id === buildId);
}

export async function associateBuildWithGroup(client, group, buildId) {
  if (await groupHasBuild(client, group.id, buildId)) return 'already-associated';
  try {
    await client.request(`/v1/betaGroups/${group.id}/relationships/builds`, {
      method: 'POST',
      body: { data: [{ type: 'builds', id: buildId }] },
    });
    return 'associated';
  } catch (error) {
    const groupName = group.attributes?.name || group.id;
    try {
      if (await groupHasBuild(client, group.id, buildId)) return 'already-associated';
    } catch (confirmationError) {
      throw new Error(`Failed to associate build ${buildId} with beta group "${groupName}": ${error.message}; confirmation failed: ${confirmationError.message}`);
    }
    throw new Error(`Failed to associate build ${buildId} with beta group "${groupName}": ${error.message}`);
  }
}

async function enableAutomaticNotifications(client, detail) {
  if (detail.attributes?.autoNotifyEnabled === true) return false;
  await client.request(`/v1/buildBetaDetails/${detail.id}`, {
    method: 'PATCH',
    body: {
      data: { type: 'buildBetaDetails', id: detail.id, attributes: { autoNotifyEnabled: true } },
    },
  });
  return true;
}

export async function distributeBuildToBetaGroups({
  client,
  bundleId,
  appId = '',
  version,
  buildNumber,
  betaGroups,
  whatsNew = '',
  locale = DEFAULT_BETA_LOCALE,
  timeoutMs = DEFAULT_TIMEOUT_MS,
  pollIntervalMs = DEFAULT_POLL_INTERVAL_MS,
}) {
  if (!Array.isArray(betaGroups) || betaGroups.length === 0) {
    throw new Error('At least one external beta group is required');
  }
  const deadline = Date.now() + timeoutMs;
  const remainingTimeout = () => {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new Error(`ASC external beta distribution exceeded ${timeoutMs}ms`);
    return remaining;
  };
  const resolvedAppId = appId || (await client.findApp(bundleId)).id;
  const groups = await findExternalBetaGroups(client, resolvedAppId, betaGroups);
  const build = await waitForValidBuild(client, {
    appId: resolvedAppId, version, buildNumber,
    timeoutMs: remainingTimeout(), pollIntervalMs,
  });
  const detail = await waitForActionableBetaDetail(
    client, build.id, remainingTimeout(), pollIntervalMs,
  );
  let externalBuildState = detail.attributes?.externalBuildState;
  if (externalBuildState === 'MISSING_EXPORT_COMPLIANCE') {
    throw new Error(`ASC build ${build.id} is MISSING_EXPORT_COMPLIANCE; resolve export compliance before external distribution`);
  }
  if (!DIRECT_DISTRIBUTION_STATES.has(externalBuildState)
      && !PENDING_REVIEW_STATES.has(externalBuildState)
      && externalBuildState !== 'READY_FOR_BETA_SUBMISSION') {
    throw new Error(`ASC build ${build.id} cannot be distributed externally from state ${String(externalBuildState)}`);
  }

  const localization = await syncWhatToTest(client, build.id, { locale, whatsNew });
  const automaticNotificationsChanged = await enableAutomaticNotifications(client, detail);

  let betaReviewSubmitted = false;
  if (externalBuildState === 'READY_FOR_BETA_SUBMISSION') {
    await client.request(
      '/v1/betaAppReviewSubmissions',
      buildResourcePost('betaAppReviewSubmissions', build.id),
    );
    betaReviewSubmitted = true;
    externalBuildState = 'WAITING_FOR_BETA_REVIEW';
  }

  const associations = [];
  for (const group of groups) {
    associations.push({
      id: group.id,
      name: group.attributes.name,
      status: await associateBuildWithGroup(client, group, build.id),
    });
  }

  let notification = 'pending-beta-review';
  if (DIRECT_DISTRIBUTION_STATES.has(externalBuildState)) {
    const hasNewAssociation = associations.some((item) => item.status === 'associated');
    if (!hasNewAssociation && automaticNotificationsChanged) {
      await client.request(
        '/v1/buildBetaNotifications',
        buildResourcePost('buildBetaNotifications', build.id),
      );
      notification = 'explicit';
    } else {
      notification = hasNewAssociation ? 'automatic' : 'already-enabled';
    }
  }

  return {
    buildId: build.id,
    processingState: 'VALID',
    externalBuildState,
    betaReviewSubmitted,
    automaticNotificationsEnabled: true,
    notification,
    localization,
    groups: associations,
  };
}
