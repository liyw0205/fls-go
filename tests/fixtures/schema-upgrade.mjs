import { ROOT, jsonFile, schemaCompatibility } from '../../packaging/release-common.mjs';
import { join } from 'node:path';

export function schemaUpgradeFixture(target) {
  const baseline=jsonFile(join(ROOT,'packaging/schema-baseline.json'));
  return {from_tag:baseline.tag,from_commit:baseline.commit,archive_sha256:baseline.assets[target.id].sha256,from_schema:baseline.schema.max,to_schema:schemaCompatibility().max,account_credentials_migrated:true,settings_preserved:true,key_preserved:true,checkpoint:{id:'a'.repeat(32),database_sha256:'b'.repeat(64),from_schema:baseline.schema.max,verified:true,recovered:true,original_preserved:true}};
}
