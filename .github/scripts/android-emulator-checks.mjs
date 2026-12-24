// This entry point is for the GitHub-hosted emulator only; never run locally.
import { spawnSync } from 'node:child_process';
import { closeSync, mkdirSync, openSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';

if (process.env.GITHUB_ACTIONS !== 'true') {
  throw new Error('Android validation must run on the GitHub-hosted runner.');
}

const evidence = resolve('android-test-results');
mkdirSync(evidence, { recursive: true });
const liveEnabled = process.env.GULUDRIVE_RUN_LIVE_UI === 'true';
writeFileSync(resolve(evidence, 'candidate.json'), JSON.stringify({
  commit: process.env.GITHUB_SHA,
  ref: process.env.GITHUB_REF,
  runUrl: `${process.env.GITHUB_SERVER_URL}/${process.env.GITHUB_REPOSITORY}/actions/runs/${process.env.GITHUB_RUN_ID}`,
  emulator: 'API 35 google_apis x86_64 / pixel_2',
  media: process.env.GULUDRIVE_LIVE_UI_ONLY === 'true'
    ? 'Configured external BMP and MP4 paths; codec evidence collected at runtime'
    : 'Generated 90s H.264/AAC MP4 fixture',
  backend: process.env.GULUDRIVE_LIVE_UI_ONLY === 'true'
    ? 'Configured external GulUDrive service (credentials omitted)'
    : liveEnabled
      ? 'Production GulUDrive HTTP handler with temporary in-memory storage fixture'
      : 'Controlled MockWebServer API and media fixture',
}, null, 2));

function capture(command, args, filename) {
  const output = openSync(resolve(evidence, filename), 'w');
  try {
    const result = spawnSync(command, args, { stdio: ['ignore', output, 'inherit'] });
    if (result.error || result.status !== 0) {
      console.error(`Evidence capture failed: ${filename}`, result.error ?? result.status);
    }
  } finally {
    closeSync(output);
  }
}

spawnSync('adb', ['logcat', '-c'], { stdio: 'inherit' });
if (liveEnabled && ['GULUDRIVE_LIVE_SERVICE_URL', 'GULUDRIVE_LIVE_USERNAME', 'GULUDRIVE_LIVE_PASSWORD', 'GULUDRIVE_LIVE_BMP_PATH', 'GULUDRIVE_LIVE_MP4_PATH'].some((name) => !process.env[name])) {
  throw new Error('Live UI validation requires all configured service, account, and media-path values.');
}
const liveArgumentNames = ['liveServiceUrl', 'liveUsername', 'livePassword', 'liveBmpPath', 'liveMp4Path'];
const liveEnvironmentNames = ['GULUDRIVE_LIVE_SERVICE_URL', 'GULUDRIVE_LIVE_USERNAME', 'GULUDRIVE_LIVE_PASSWORD', 'GULUDRIVE_LIVE_BMP_PATH', 'GULUDRIVE_LIVE_MP4_PATH'];
const liveArguments = liveEnabled ? [
  ...liveArgumentNames.flatMap((name, index) => {
    const value = process.env[liveEnvironmentNames[index]];
    return value ? [`-Pandroid.testInstrumentationRunnerArguments.${name}=${value}`] : [];
  }),
  ...(process.env.GULUDRIVE_LIVE_UI_ONLY === 'true'
    ? ['-Pandroid.testInstrumentationRunnerArguments.class=com.guludrive.android.LiveServicePlaybackTest']
    : []),
] : [];
const tests = spawnSync('gradle', [
  '--no-daemon', '-p', 'android', 'connectedDebugAndroidTest',
  '-Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true',
  ...liveArguments,
], { stdio: 'inherit' });
// Collect while emulator-runner still owns a running device, even if tests fail.
// Individual tests save screenshots before their Activity closes and in @After.
const liveOnly = process.env.GULUDRIVE_LIVE_UI_ONLY === 'true';
const screenshots = liveOnly ? { status: 0 } : spawnSync('adb', [
  'pull', '/sdcard/Android/data/com.guludrive.android.debug/files/cloud-evidence', evidence,
], { stdio: 'inherit' });
const liveEvidence = spawnSync('adb', [
  'pull', '/sdcard/Android/data/com.guludrive.android.debug/files/live-evidence', resolve(evidence, 'live-evidence'),
], { stdio: 'inherit' });
capture('adb', ['exec-out', 'screencap', '-p'], 'after-instrumentation.png');
capture('adb', ['logcat', '-d', '-t', '20000'], 'logcat.txt');
capture('adb', ['shell', 'dumpsys', 'package', 'com.guludrive.android.debug'], 'installed-package.txt');
capture('adb', ['shell', 'dumpsys', 'media.player'], 'media-player.txt');
capture('adb', ['shell', 'dumpsys', 'media.metrics'], 'media-metrics.txt');
writeFileSync(resolve(evidence, 'execution.json'), JSON.stringify({
  instrumentationExitCode: tests.status,
  instrumentationError: tests.error?.message,
  interactionEvidenceCopied: liveOnly ? null : screenshots.status === 0,
  liveUiEvidenceCopied: !liveEnabled || liveEvidence.status === 0,
}, null, 2));

if (tests.error) console.error(tests.error);
process.exitCode = tests.status ?? 1;
if (process.exitCode === 0 && !liveOnly && screenshots.status !== 0) process.exitCode = 1;
if (process.exitCode === 0 && liveEnabled && liveEvidence.status !== 0) process.exitCode = 1;
