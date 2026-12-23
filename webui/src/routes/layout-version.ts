/**
 * Fork 的正式版本标签只有 `vX.Y.Z` 与 `vX.Y.Z-enoch.N` 两种。
 * `dev`、镜像的 `sha-...` 以及预发布标签都不参与更新比较。
 */
export interface ForkVersion {
  major: number;
  minor: number;
  patch: number;
  /** 无 enoch 后缀为 0，`enoch.N` 记为 N（同一上游版本上的 Fork 迭代更新）。 */
  fork: number;
}

const FORK_VERSION_PATTERN = /^v(\d+)\.(\d+)\.(\d+)(?:-enoch\.(\d+))?$/;

export function parseForkVersion(value: string): ForkVersion | null {
  const match = FORK_VERSION_PATTERN.exec(value.trim());
  if (!match) return null;
  return {
    major: Number(match[1]),
    minor: Number(match[2]),
    patch: Number(match[3]),
    fork: match[4] === undefined ? 0 : Number(match[4]),
  };
}

export function compareForkVersions(a: ForkVersion, b: ForkVersion): number {
  return (
    a.major - b.major ||
    a.minor - b.minor ||
    a.patch - b.patch ||
    a.fork - b.fork
  );
}

export function isNewerForkRelease(current: string, latest: string): boolean {
  const currentVersion = parseForkVersion(current);
  const latestVersion = parseForkVersion(latest);
  if (!currentVersion || !latestVersion) return false;
  return compareForkVersions(latestVersion, currentVersion) > 0;
}
