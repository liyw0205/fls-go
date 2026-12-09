import { ROOT, jsonFile, schemaCompatibility } from '../../packaging/release-common.mjs';
import { join } from 'node:path';

export function schemaUpgradeFixture(target) {
  const baseline=jsonFile(join(ROOT,'packaging/schema-baseline.json'));
  return {from_tag:baseline.tag,from_commit:baseline.commit,archive_sha256:baseline.assets[target.id].sha256,from_schema:baseline.schema.max,to_schema:schemaCompatibility().max,settings_preserved:true,key_preserved:true};
}
