import { ProcessConfig, ProcessEntry } from '../types/config';

export const DEFAULT_POLL_INTERVAL_MS = 5000;
export const DEFAULT_WATCH_INTERVAL_MS = 10000;
export const DEFAULT_RESTART_DELAY_MS = 30000;

/** 화면 · 서버의 다른 경로와 겹쳐서 그룹 slug 로 쓸 수 없는 값 */
export const RESERVED_SLUGS = ['all', 'api', 'config', 'static', 'log-config'];

const MAX_FILE_PATTERNS = 10;

/** 패턴을 비워 두었을 때 시작 스크립트 폴더 아래에서 찾는 깊이 (Go 서버의 defaultPatternDepth). 로그는 한 단계 더 */
const DEFAULT_PATTERN_DEPTH = { log: 5, ini: 3 };

const dirname = (file: string) => file.slice(0, file.lastIndexOf('/')) || '/';

/** 서버의 기본 폴더. 비워 두면 /home/<user> (root 는 /root). (Go 서버의 Server.baseDir) */
export const baseDirOf = (server: { baseDir?: string; user?: string }): string =>
  server.baseDir || (server.user === 'root' ? '/root' : `/home/${server.user ?? ''}`);

/**
 * 시작 스크립트의 절대 경로. '/' 로 시작하지 않으면 서버 기본 폴더(baseDirOf) 기준 상대 경로다. (Go 서버의 Server.scriptPath)
 */
export const scriptPath = (startScript: string | undefined, baseDir: string): string | undefined =>
  !startScript || startScript.startsWith('/') ? startScript : `${baseDir}/${startScript}`;

/** 시작 스크립트를 상대 경로로 적어도 되는 모양인지 (start.sh, bin/start.sh. '..' · '//' 금지) */
const isSafeRelativePath = (value: string) =>
  /^[A-Za-z0-9._-][A-Za-z0-9._/-]*$/.test(value) && !/(^|\/)\.\.?(\/|$)|\/\/|\/$/.test(value);

/** 상대 경로 패턴을 시작 스크립트 폴더 기준 절대 경로로 바꾼다. (Go 서버의 resolvePattern) */
function resolvePattern(startScript: string | undefined, pattern: unknown): { pattern: string } | { problem: string } {
  if (typeof pattern !== 'string') return { problem: '문자열이어야 합니다' };
  if (pattern.startsWith('/')) return { pattern };
  if (!startScript) return { problem: '상대 경로는 시작 스크립트 폴더 기준이므로 시작 스크립트가 필요합니다' };
  if (pattern === '' || pattern === '..' || pattern.startsWith('../') || /(^|\/)\.\.?(\/|$)|\/\/|\/$/.test(pattern)) {
    return { problem: '시작 스크립트 폴더 밖을 가리키거나 올바르지 않은 경로입니다' };
  }
  return { pattern: `${dirname(startScript)}/${pattern}` };
}

/**
 * 실제로 쓰는 로그 · INI 파일 패턴(절대 경로)과, 없으면 그 이유. (Go 서버의 Process.EffectivePatterns)
 *   적어 둔 패턴이 있으면: 상대 경로는 시작 스크립트 폴더 기준, 절대 경로는 그대로
 *   비워 두었으면: 시작 스크립트 폴더 아래 *.log(5단계) / *.ini(3단계)
 */
export function effectivePatterns(
  process: { startScript?: string; logFiles?: string[]; iniFiles?: string[] },
  root: 'log' | 'ini'
): { patterns: string[]; problem?: string } {
  const ext = root === 'ini' ? '.ini' : '.log';
  const explicit = root === 'ini' ? process.iniFiles : process.logFiles;
  if (!explicit || explicit.length === 0) {
    if (!process.startScript) {
      return { patterns: [], problem: `시작 스크립트가 등록되지 않아 ${ext} 파일을 찾을 폴더가 없습니다 (설정에서 시작 스크립트나 패턴을 적어 주세요)` };
    }
    const base = dirname(process.startScript);
    const build = (dir: string, depth: number) => Array.from({ length: depth }, (_, i) => `${dir}/${'*/'.repeat(i)}*${ext}`);
    // 로그는 한 단계 위 폴더부터 (bin/start.sh 옆의 logs/). 위 폴더가 너무 얕으면 시작 스크립트 폴더부터. (Go 서버와 같은 규칙)
    if (root === 'log') {
      const parent = build(dirname(base), DEFAULT_PATTERN_DEPTH.log + 1);
      if (!checkFilePattern(parent[0], false)) return { patterns: parent };
    }
    const patterns = build(base, DEFAULT_PATTERN_DEPTH[root]);
    if (checkFilePattern(patterns[0], root === 'ini')) {
      return { patterns: [], problem: `시작 스크립트 폴더(${base})가 너무 얕아 자동으로 찾지 않습니다 (설정에서 패턴을 적어 주세요)` };
    }
    return { patterns };
  }
  const patterns: string[] = [];
  for (const pattern of explicit) {
    const resolved = resolvePattern(process.startScript, pattern);
    if ('problem' in resolved) return { patterns: [], problem: resolved.problem };
    patterns.push(resolved.pattern);
  }
  return { patterns };
}

/** 업데이트할 때 적는 버전 (Go 서버 versionPattern 과 같은 규칙). 버전 폴더 이름(<이름>@<버전>)에 그대로 쓴다. */
export const VERSION_PATTERN = /^[0-9A-Za-z][0-9A-Za-z._+-]{0,39}$/;

/**
 * 로그 폴더 하나를 패턴으로 바꾼다. 그 폴더와 아래 두 단계 폴더의 *.log (logs/2026/11/app.log 까지)
 * 설정에서 로그 폴더를 [찾아보기]로 고를 때와 예전 설정의 logDir 에 쓴다. (Go 서버 logDirPatterns 와 같은 규칙)
 */
export function logDirPatterns(dir: string): string[] {
  return [`${dir}/*.log`, `${dir}/*/*.log`, `${dir}/*/*/*.log`];
}

// 로그 · INI 파일 패턴의 문제를 돌려준다. (문제가 없으면 '') Go 서버의 checkFilePattern 과 같은 규칙이다.
//
//   허용: /opt/app/logs/*.log, /opt/app/logs/*, /opt/app/logs/*/*.log, /opt/app/conf/app.ini
//   거부: /home/*, /*/app.log (앞 두 폴더에 와일드카드), /opt/app/**, /opt/../etc/*.ini
export function checkFilePattern(pattern: unknown, ini: boolean): string {
  if (typeof pattern !== 'string' || !/^\/[A-Za-z0-9._/*?-]+$/.test(pattern) || /(^|\/)\.\.?(\/|$)|\/\/|.\/$/.test(pattern)) {
    return '영문 · 숫자 · . _ - / 와 * ? 로 된 절대 경로가 필요합니다';
  }
  if (pattern.includes('**')) return '** 는 쓸 수 없습니다';
  const segments = pattern.slice(1).split('/');
  if (segments.length < 2 || /[*?]/.test(segments[0] + segments[1])) {
    return '앞의 두 폴더는 와일드카드 없이 적어야 합니다 (예: /opt/app/logs/*.log)';
  }
  if (ini && !segments[segments.length - 1].toLowerCase().endsWith('.ini')) return '.ini 로 끝나야 합니다';
  return '';
}

type Condition = Pick<ProcessEntry, 'matchName' | 'matchArgs' | 'matchRegex'>;

/** 실행 판단 조건이 하나라도 있는지 (Go 서버의 Process.hasCondition) */
/**
 * 실행 중인 프로세스의 명령줄로 실행 판단 조건을 만든다. (조건 창의 '실행 중인 프로세스에서 고르기')
 *   실행 이름: 첫 단어의 파일 이름 (/usr/bin/java → java)
 *   명령줄 문자열: 실행하는 프로그램 파일로 보이는 인자 하나 (.jar · .py · .js · .sh 등 → / 가 들어간 인자 → 옵션이 아닌 첫 인자).
 *                  옵션 값(포트 · 날짜 등)은 바뀔 수 있어 넣지 않는다. 없으면 이름만 쓴다.
 */
export function conditionFromCommand(command: string): { matchName: string; matchArgs: string } {
  const [program = '', ...args] = command.trim().split(/\s+/);
  const matchName = program.slice(program.lastIndexOf('/') + 1);
  const plain = args.filter(arg => !arg.startsWith('-'));
  const matchArgs =
    plain.find(arg => /\.(jar|war|py|js|mjs|cjs|ts|sh|rb|pl|php|exe|dll)$/i.test(arg)) ?? plain.find(arg => arg.includes('/')) ?? plain[0] ?? '';
  return { matchName, matchArgs };
}

export const hasCondition = (p: Condition) => Boolean(p.matchName || p.matchArgs || p.matchRegex);

/** 실행 판단 조건을 사람이 읽는 문장으로 (카드의 마우스 설명 · 검색) */
export function describeCondition(p: Condition): string {
  if (p.matchRegex) return `명령줄이 정규식 ${p.matchRegex} 에 맞는 프로세스`;
  const parts = [p.matchName && `실행 파일 이름이 ${p.matchName}`, p.matchArgs && `명령줄에 "${p.matchArgs}" 포함`].filter(Boolean);
  return parts.length > 0 ? `${parts.join(', ')} 인 프로세스` : '실행 판단 조건 없음';
}

/**
 * 예전 설정 파일(화면 표시용 match 정규식 + 자동 재시작용 watchName · watchArgs)을 가져올 때 조건 하나로 바꾼다.
 * Go 서버의 migrateMatch 와 같은 규칙: 감시 조건이 있으면 그것을, 없으면 match 를 정규식 조건으로 쓴다.
 */
export function migrateLegacyMatch(raw: unknown): unknown {
  if (typeof raw !== 'object' || raw === null || !Array.isArray((raw as { processes?: unknown }).processes)) return raw;
  const config = raw as { processes: unknown[] };
  return {
    ...config,
    processes: config.processes.map(item => {
      if (typeof item !== 'object' || item === null) return item;
      const { match, watchName, watchArgs, ...process } = item as Record<string, unknown> & { match?: unknown; watchName?: unknown; watchArgs?: unknown };
      if (hasCondition(process as Condition)) return process;
      if (watchName || watchArgs) return { ...process, matchName: watchName || undefined, matchArgs: watchArgs || undefined };
      return match ? { ...process, matchRegex: match } : process;
    }),
  };
}

export type ValidationResult = { ok: true; config: ProcessConfig } | { ok: false; errors: string[] };

/**
 * 설정 값을 검사하고, 문제를 하나에서 멈추지 않고 모두 모아서 돌려준다. (불러오기 · 편집 · 가져오기)
 * Go 서버도 저장 전에 같은 규칙으로 다시 검사한다. (backend/internal/service/process-service/config.go)
 *
 * 에러는 "servers[2].host: ..." 형식이다. 편집 화면이 이 형식에서 문제가 있는 칸을 찾는다.
 */
export function validateProcessConfig(raw: unknown): ValidationResult {
  const isObject = (value: unknown): value is Record<string, unknown> =>
    typeof value === 'object' && value !== null && !Array.isArray(value);
  const isText = (value: unknown): value is string => typeof value === 'string' && value.trim() !== '';
  // 원격 명령에 그대로 들어가므로 셸 특수문자가 없는 절대 경로만 허용한다. ('..', '//' 도 금지)
  const isSafePath = (value: unknown) =>
    typeof value === 'string' && /^\/[A-Za-z0-9._/-]+$/.test(value) && !/(^|\/)\.\.?(\/|$)|\/\/|.\/$/.test(value);

  if (!isObject(raw)) {
    return { ok: false, errors: ['최상위 값은 객체여야 합니다 ({ "groups": [...], "servers": [...], "processes": [...] })'] };
  }

  const errors: string[] = [];
  const { groups, servers, processes } = raw;
  for (const field of ['pollIntervalMs', 'watchIntervalMs', 'restartDelayMs'] as const) {
    const value = raw[field];
    if (value !== undefined && !(Number.isInteger(value) && (value as number) >= 1000)) {
      errors.push(`${field}: 1000 이상이어야 합니다`);
    }
  }
  if (!Array.isArray(groups) || !Array.isArray(servers) || !Array.isArray(processes)) {
    errors.push('groups, servers, processes: 배열이 필요합니다');
    return { ok: false, errors };
  }

  // 같은 값이 앞에서 나왔으면 중복 에러를 추가한다.
  const checkUnique = (seen: Set<string>, value: unknown, at: string) => {
    if (seen.has(String(value))) errors.push(`${at}: '${value}' 가 중복됩니다`);
    seen.add(String(value));
  };

  const slugs = new Set<string>();
  groups.forEach((group: unknown, i: number) => {
    const at = `groups[${i}]`;
    if (!isObject(group)) return errors.push(`${at}: 객체여야 합니다`);
    if (typeof group.slug !== 'string' || !/^[a-z0-9][a-z0-9-]*$/.test(group.slug)) {
      errors.push(`${at}.slug: 영문 소문자 · 숫자 · '-' 로 써야 합니다`);
    } else if (RESERVED_SLUGS.includes(group.slug)) {
      errors.push(`${at}.slug: '${group.slug}' 는 쓸 수 없습니다`);
    } else {
      checkUnique(slugs, group.slug, `${at}.slug`);
    }
    if (!isText(group.name)) errors.push(`${at}.name: 비어 있습니다`);
  });

  const serverIds = new Set<string>();
  /** 서버 id → 기본 폴더 (시작 스크립트 상대 경로 확인용, 비워 두면 /home/<user>) */
  const baseDirs = new Map<string, string>();
  servers.forEach((server: unknown, i: number) => {
    const at = `servers[${i}]`;
    if (!isObject(server)) return errors.push(`${at}: 객체여야 합니다`);
    if (!isText(server.id)) errors.push(`${at}.id: 비어 있습니다`);
    else checkUnique(serverIds, server.id, `${at}.id`);
    if (!slugs.has(String(server.group))) errors.push(`${at}.group: 등록된 그룹이 아닙니다`);
    if (typeof server.host !== 'string' || !/^[A-Za-z0-9.:-]+$/.test(server.host)) {
      errors.push(`${at}.host: 호스트 이름이나 IP 가 필요합니다`);
    }
    if (server.port !== undefined && !(Number.isInteger(server.port) && (server.port as number) >= 1 && (server.port as number) <= 65535)) {
      errors.push(`${at}.port: 1~65535 사이여야 합니다`);
    }
    if (!isText(server.user)) errors.push(`${at}.user: 비어 있습니다`);
    if (!isText(server.password) && server.hasPassword !== true) errors.push(`${at}.password: 비어 있습니다`);
    if (server.baseDir !== undefined && !isSafePath(server.baseDir)) {
      errors.push(`${at}.baseDir: 영문 · 숫자 · . _ - / 로 된 절대 경로가 필요합니다`);
    }
    baseDirs.set(
      String(server.id),
      baseDirOf({ baseDir: typeof server.baseDir === 'string' ? server.baseDir : undefined, user: typeof server.user === 'string' ? server.user : undefined })
    );
  });

  const processIds = new Set<string>();
  processes.forEach((process: unknown, i: number) => {
    const at = `processes[${i}]`;
    if (!isObject(process)) return errors.push(`${at}: 객체여야 합니다`);
    if (!isText(process.id)) errors.push(`${at}.id: 비어 있습니다`);
    else checkUnique(processIds, process.id, `${at}.id`);
    if (!serverIds.has(String(process.server))) errors.push(`${at}.server: 등록된 서버가 아닙니다`);

    for (const field of ['matchName', 'matchArgs', 'matchRegex'] as const) {
      if (process[field] !== undefined && typeof process[field] !== 'string') errors.push(`${at}.${field}: 문자열이어야 합니다`);
    }
    if (isText(process.matchRegex)) {
      try {
        new RegExp(process.matchRegex);
      } catch {
        errors.push(`${at}.matchRegex: 올바른 정규식이 필요합니다`);
      }
      if (isText(process.matchName) || isText(process.matchArgs)) {
        errors.push(`${at}.matchRegex: 정규식은 실행 이름 · 명령줄 문자열과 함께 쓸 수 없습니다`);
      }
    }
    if (isText(process.matchName) && !/^[^/\s]+$/.test(process.matchName)) {
      errors.push(`${at}.matchName: 경로 · 공백 없는 실행 파일 이름이 필요합니다 (예: java)`);
    }

    // '/' 로 시작하지 않으면 서버 기본 폴더 기준 상대 경로 (Go 서버와 같은 규칙)
    const baseDir = baseDirs.get(String(process.server)) ?? '';
    const rawScript = process.startScript;
    if (rawScript !== undefined) {
      if (typeof rawScript !== 'string' || (rawScript.startsWith('/') ? !isSafePath(rawScript) : !isSafeRelativePath(rawScript))) {
        errors.push(`${at}.startScript: 영문 · 숫자 · . _ - / 로 된 경로가 필요합니다 (기본 폴더 밖 '..' 은 안 됩니다)`);
      } else if (!rawScript.startsWith('/') && !isSafePath(scriptPath(rawScript, baseDir))) {
        errors.push(`${at}.startScript: 기본 폴더(${baseDir}) 기준 경로가 올바르지 않습니다. 서버의 기본 폴더를 적어 주세요 (또는 / 로 시작하는 전체 경로)`);
      }
    }
    for (const field of ['logFiles', 'iniFiles'] as const) {
      const patterns = process[field];
      if (patterns === undefined) continue;
      if (!Array.isArray(patterns)) {
        errors.push(`${at}.${field}: 배열이어야 합니다`);
        continue;
      }
      if (patterns.length > MAX_FILE_PATTERNS) errors.push(`${at}.${field}: 패턴은 ${MAX_FILE_PATTERNS}개까지 적을 수 있습니다`);
      for (const pattern of patterns) {
        const startScript = typeof rawScript === 'string' ? scriptPath(rawScript, baseDir) : undefined;
        const resolved = resolvePattern(startScript, pattern);
        const problem = 'problem' in resolved ? resolved.problem : checkFilePattern(resolved.pattern, field === 'iniFiles');
        if (problem) errors.push(`${at}.${field}: ${pattern}: ${problem}`);
      }
    }

    if (process.autoRestart !== undefined && typeof process.autoRestart !== 'boolean') {
      errors.push(`${at}.autoRestart: true 또는 false 여야 합니다`);
    }
    if (process.autoRestart === true && !hasCondition(process as Condition)) {
      errors.push(`${at}.autoRestart: 자동 재시작에는 실행 판단 조건이 필요합니다`);
    }
    if (process.autoRestart === true && process.startScript === undefined) {
      errors.push(`${at}.startScript: 자동 재시작에는 시작 스크립트가 필요합니다`);
    }
  });

  return errors.length > 0 ? { ok: false, errors } : { ok: true, config: raw as unknown as ProcessConfig };
}
