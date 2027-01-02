import { ROOT, command, context, parseTag, githubOutputs } from './release-common.mjs';

export function releaseMatrices(selected) {
  const include=selected.map(({id,runner,native_smoke})=>({target:id,runner,native_smoke}));
  const smoke=include.filter(row=>row.native_smoke);
  return {matrix:JSON.stringify({include}),smoke_matrix:JSON.stringify({include:smoke}),has_smoke:smoke.length>0};
}

if (import.meta.main) {
  try {
    const tag=process.env.TAG;parseTag(tag);
    const commit=process.env.COMMIT || command('git',['rev-parse','--verify',`refs/tags/${tag}^{commit}`]).trim();
    const identity=context(ROOT,tag,commit);
    const outputs={tag,version:identity.version,commit,epoch:identity.epoch,channel:identity.channel,...releaseMatrices(identity.selected)};
    githubOutputs(outputs);
    console.log(JSON.stringify(outputs,null,2));
  } catch(error){console.error(error.message);process.exitCode=1;}
}
