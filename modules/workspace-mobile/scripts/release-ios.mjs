import {execFileSync} from 'node:child_process';
import {mkdir, mkdtemp, readdir} from 'node:fs/promises';
import path from 'node:path';

const teamID = process.env.WORKSPACE_APPLE_TEAM;
const args = process.argv.slice(2);
if (process.platform !== 'darwin' || !/^[A-Z0-9]{10}$/.test(teamID || '') ||
    args.length > 1 || (args.length && args[0] !== '--upload')) {
  throw Error('On the Mac set WORKSPACE_APPLE_TEAM and run npm run release:ios [-- --upload].');
}

const root = path.resolve(import.meta.dirname, '..');
const run = (tool, argv) => execFileSync(tool, argv, {cwd:root, stdio:'inherit'});
const output = path.join(root, '../../.loom-acceptance/testflight');
await mkdir(output, {recursive:true, mode:0o700});
const dir = await mkdtemp(path.join(output, 'internal-'));
const archive = path.join(dir,'Loom.xcarchive');
const options = path.join(dir,'ExportOptions.plist');
const destination = args.length ? 'upload' : 'export';

run('npm',['run','sync:ios']);
// Archive without a development profile. Xcode signs for distribution during
// export, so the very first internal build does not require a registered phone.
run('xcodebuild',['-quiet','-project','ios/App/App.xcodeproj','-scheme','App','-configuration','Release',
  '-destination','generic/platform=iOS','-archivePath',archive,'CODE_SIGNING_ALLOWED=NO','archive']);
const app = path.join(archive, 'Products/Applications/App.app');
const info = (target,key) => execFileSync('plutil',['-extract',key,'raw',path.join(target,'Info.plist')],{encoding:'utf8'}).trim();
const bundle = info(app,'CFBundleIdentifier');
if (bundle !== 'org.example.loom.ios') throw Error('Unexpected iOS bundle identifier.');
if ((await readdir(app,{recursive:true})).some(file=>/(^|\/)(pairing-request|appearance-request)\.json$|\.loom-theme\.json$|\.(p8|p12|key|pem)$/i.test(file))) {
  throw Error('A private configuration file is present in the archive.');
}
// An unsigned archive exports successfully but loses the shared container.
// Supply just the App Group on both bundles before Xcode provisions and
// replaces these local signatures with the team's distribution signatures.
const share = path.join(app,'PlugIns/InboxShare.appex');
const group = info(app,'LoomInboxAppGroup');
if (group !== 'group.'+bundle+'.inbox' || info(share,'LoomInboxAppGroup') !== group ||
    info(share,'CFBundleIdentifier') !== bundle+'.InboxShare') {
  throw Error('App and InboxShare must use the same release App Group.');
}
const shared = path.join(dir,'Shared.plist');
execFileSync('plutil',['-convert','xml1','-o',shared,'-'],{input:JSON.stringify({
  'com.apple.security.application-groups':[group],
})});
for (const target of [share,app]) {
  run('codesign',['--force','--sign','-','--entitlements',shared,'--generate-entitlement-der',target]);
}
execFileSync('plutil',['-convert','xml1','-o',options,'-'],{input:JSON.stringify({
  method:'app-store-connect', teamID, destination, signingStyle:'automatic',
  testFlightInternalTestingOnly:true, manageAppVersionAndBuildNumber:false, stripSwiftSymbols:true, uploadSymbols:true,
})});
run('xcodebuild',['-exportArchive','-allowProvisioningUpdates','-archivePath',archive,
  '-exportPath',path.join(dir,destination),'-exportOptionsPlist',options]);
console.log(destination === 'upload' ? 'Uploaded to internal TestFlight for processing.' : 'Local signed export: '+dir);
