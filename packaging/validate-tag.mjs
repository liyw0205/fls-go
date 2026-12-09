import { ROOT, command, context, parseTag, githubOutputs } from './release-common.mjs';

try {
  const tag=process.env.TAG;parseTag(tag);
  const commit=process.env.COMMIT || command('git',['rev-parse','--verify',`refs/tags/${tag}^{commit}`]).trim();
  const identity=context(ROOT,tag,commit);
  const matrix=targets=>JSON.stringify({include:targets.map(target=>({target:target.id,runner:target.runner,native_smoke:target.native_smoke}))});
  const outputs={tag,version:identity.version,commit,epoch:identity.epoch,channel:identity.channel,matrix:matrix(identity.selected),smoke_matrix:matrix(identity.selected.filter(target=>target.native_smoke))};
  githubOutputs(outputs);
  console.log(JSON.stringify(outputs,null,2));
} catch(error){console.error(error.message);process.exitCode=1;}
