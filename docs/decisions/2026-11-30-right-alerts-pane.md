# 2026-11-30 우측 통합 알림 패인(`pier alerts`) 설계 결정

## 1. 배경 및 요구사항
- 좌측 사이드바가 표시하는 여러 세션/탭의 실시간 상태를, 지금 보고 있는 세션이 아닌 곳에서 온 알람까지 한눈에 파악할 수 있는 통합 알림 창이 필요하다.
- 각 알람이 어느 탭(세션)에서 왔는지, 어떤 상태인지(승인 필요 대기 중 / 진행 중 / 완료 / 에러)를 **승인 요청 우선 → 최신 시간순**으로 정렬해 보여주고, 클릭(또는 선택 후 `Enter`) 시 해당 탭/패인으로 즉시 이동한다.

## 2. 실측 제약사항
- **현재 tmux 창 폭**: `125 cols` (좌측 `pier` `30` + 경계 `1` + 작업 패인 `94`).
  - 좌(`30`) + 중앙 + 우(`30`) 3단 구성 시 작업 패인이 좁아지므로, 자동 생성 시 최소 창 폭 가드(`MinWindowWidthForAlerts = 100`)와 전역 토글(`prefix+a`, `@pier_alerts`)을 둔다.
- **에이전트별 공식 훅 차이**:
  - `claude`: `PermissionRequest`, `Notification`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `Stop`, `SessionStart`, `SessionEnd` 지원 → 승인 대기(도구명/인자 포함)·진행 중·완료·입력 대기 모두 감지 가능.
  - `agy`: [hooks.md](file:///Users/jangho/.gemini/antigravity-cli/builtin/skills/agy-customizations/docs/hooks.md) 기준 `SessionStart`, `PreInvocation`, `PostToolUse`, `Stop`만 공식 지원(`PreToolUse`는 1.4.1에서 제거, `PermissionRequest`/`Notification` 없음). 따라서 `agy`는 공식 훅으로 `진행 중 / 완료 / 에러(terminationReason == "ERROR")`까지만 감지한다.

## 3. 확정 의사결정
1. **레이아웃**: 우측 별도 tmux 패인(`@pier=alerts`, 폭 `30 cols`, `pier alerts` 실행)으로 3단 레이아웃 구성. `prefix+a`로 전역 표시/숨김을 전환한다.
2. **표시 범위 및 정렬**: 현재 보고 있는 세션뿐 아니라 모든 활성 AI 에이전트 세션을 통합 표시한다.
   - 1순위: `permission` (승인/입력 대기) 상단 고정 — 최신 시간순
   - 2순위: 그 외 활성 상태 (`error`, `working`, `done`, `idle`) — 최신 시간순
   - 3순위: 기록된 상태가 없는 에이전트 패인 (`unknown`) — 하단
3. **감지 방식**: `tmux capture-pane` 화면 스크래핑 휴리스틱은 배제하고 공식 훅만 사용한다. Claude `Notification` 훅을 추가 연동하고, `state.PaneState`에 `alert`·`error` 필드를 기록해 도구명/인자·알림 메시지·에러 사유를 노출한다.

## 갱신 (2026-11-30): 액션 필요 항목 전용 + 자동 표시/숨김 전환
- **배경**: 좌측 사이드바가 이미 전체 세션의 `working`·`waiting`·`unknown` 상태를 표시하므로, 우측 패널에 전체 세션을 나열하면 좌측과 역할이 중복된다.
- **확정 변경**:
  1. **표시 대상 한정**: 지금 즉시 사용자 액션이 필요한 항목만 표시한다(`permission` 승인 요청, `question` 선택/입력 대기, 비정상 `error` 중단). 수행 중(`working`)·완료(`done`)·대기(`idle`)·`unknown`·과거 히스토리는 표시하지 않는다.
  2. **자동 표시 / 자동 숨김**: 액션이 필요한 알람이 1건 이상 생기면 활성 세션 우측에 패널을 자동으로 띄우고(`@pier_alerts` 음소거 상태가 아닐 때), 해당 액션을 처리하거나 해제해 0건이 되면 우측 패널이 자동으로 종료·사라진다.
  3. **여러 줄 요약 카드**: 1줄로 자르지 않고 여러 줄 래핑으로 필요한 액션의 핵심(도구명/명령/질문/에러 요약)을 보여준다. 카드 아무 곳이나 클릭(또는 `Enter`)하면 해당 세션/패인으로 이동한다.
  4. **`agy` 질문 대기 감지**: 공식 훅(`Stop` 비정상 종료)과 함께, `working` 상태인 `agy` 패인의 `transcriptPath` 끝부분에서 마지막 스텝이 `PLANNER_RESPONSE`의 `ask_question` 호출인 경우를 감지해 질문 요약을 띄우고 응답 완료 시 자동 해제한다.

## 갱신 (2026-12-01): `waiting` 턴 텍스트 질문 감지 + `transcript.jsonl` 우선 읽기 + `claude` 배지
- **실측 발견**:
  1. `agy --dangerously-skip-permissions` / Claude `bypassPermissions` 환경에서는 도구 승인 훅(`PermissionRequest`)이 거의 발생하지 않고, 대부분의 사용자 액션 요청이 `waiting` 턴(`Stop`) 끝의 일반 텍스트 확인 질문(예: `"...까지 실행할까요?"`) 형태로 발생했다.
  2. `agy` 훅 페이로드의 `transcriptPath`가 경량 `transcript.jsonl` 대신 대용량 `transcript_full.jsonl`을 가리키는 경우가 있어, 끝 64 KB만 읽으면 마지막 스텝이 잘릴 위험이 있었다.
- **확정 변경**:
  1. **`transcript.jsonl` 우선 읽기 + 256 KB 꼬리 버퍼**: `transcript_full.jsonl` 경로가 들어오면 같은 디렉토리의 `transcript.jsonl` 존재 여부를 먼저 확인해 사용한다.
  2. **`waiting` 턴 마지막 어시스턴트 응답 질문 감지**: `agy`/`claude` 모두 `waiting` 상태에서 코드 블록을 제외한 마지막 문단이 질문(`?`/`？`)이나 명시적 확인/선택 요청이면 `? question` 카드를 우측 패널에 자동 노출한다.
  3. **`DismissedTS` 기반 `d` 해제**: `d` 키로 질문/에러 카드를 해제하면 현재 턴의 타임스탬프를 `dismissedTs`로 저장해 같은 턴이 재노출되지 않게 하고, 새 프롬프트나 다음 `Stop` 시 초기화한다.
  4. **배지 표기**: 사이드바·알림 카드의 Claude Code 축약 태그를 `cl:`에서 `claude:`로 변경한다.
