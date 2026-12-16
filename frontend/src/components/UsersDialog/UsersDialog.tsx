import React, { useCallback, useEffect, useRef, useState } from 'react';
import Icon from '../Icon/Icon';
import { UserEntry } from '../../types/config';
import { addUser, deleteUser, listUsers, updateUser } from '../../api/auth';
import { formatDateTime } from '../../utils/format';
import './UsersDialog.css';

interface UsersDialogProps {
  onClose: () => void;
}

/** 서버(auth-service)와 같은 규칙. 화면에서 먼저 알려주고, 서버가 다시 확인한다. */
const ID_PATTERN = /^[A-Za-z0-9._@-]{3,32}$/;
const MAX_NAME = 30;
const MIN_PASSWORD = 8;
const MAX_PASSWORD_BYTES = 72;

/** 추가 · 수정 폼. key 가 있으면 그 사용자를 수정한다. (아이디 · 비밀번호는 비우면 그대로) */
interface FormState {
  key: string | null;
  name: string;
  id: string;
  password: string;
  confirm: string;
}

const EMPTY_FORM: FormState = { key: null, name: '', id: '', password: '', confirm: '' };

/** 입력이 틀렸으면 그 문구, 맞으면 null */
function formProblem(form: FormState): string | null {
  const name = form.name.trim();
  if (!name) return null; // 아직 입력 전: 버튼만 막는다.
  if ([...name].length > MAX_NAME) return `이름은 ${MAX_NAME}자까지입니다`;
  if (form.id && !ID_PATTERN.test(form.id)) return '아이디는 영문 · 숫자 · . _ @ - 로 3~32자여야 합니다';
  if (form.password) {
    if (form.password.length < MIN_PASSWORD) return `비밀번호는 ${MIN_PASSWORD}자 이상이어야 합니다`;
    if (new TextEncoder().encode(form.password).length > MAX_PASSWORD_BYTES) return '비밀번호가 너무 깁니다 (72바이트까지)';
    if (form.confirm && form.confirm !== form.password) return '비밀번호 확인이 맞지 않습니다';
  }
  return null;
}

/**
 * 사용자 관리 (관리자만 연다). 관리자가 추가한 사용자는 사용자 관리 말고 모든 기능을 쓴다.
 * 아이디 · 비밀번호는 서버에 되돌릴 수 없게 저장하므로 목록에는 이름만 보인다.
 */
const UsersDialog: React.FC<UsersDialogProps> = ({ onClose }) => {
  const [users, setUsers] = useState<UserEntry[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [form, setForm] = useState<FormState>(EMPTY_FORM);
  const [submitting, setSubmitting] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  /** 삭제를 묻는 중인 사용자 key */
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const nameRef = useRef<HTMLInputElement>(null);

  const load = useCallback(async () => {
    setLoadError(null);
    try {
      setUsers(await listUsers());
    } catch (e) {
      setLoadError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const busy = submitting || deleting;
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || busy) return;
      if (confirmDelete) setConfirmDelete(null);
      else closeRef.current();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [busy, confirmDelete]);

  const editing = form.key !== null;
  const problem = formProblem(form);
  const passwordMismatch = form.password !== '' && form.confirm !== form.password;
  const ready =
    !busy &&
    problem === null &&
    form.name.trim() !== '' &&
    (editing || (form.id !== '' && form.password !== '')) &&
    !passwordMismatch;

  const startEdit = (user: UserEntry) => {
    setForm({ key: user.key, name: user.name, id: '', password: '', confirm: '' });
    setFormError(null);
    setNotice(null);
    setConfirmDelete(null);
    nameRef.current?.focus();
  };

  const resetForm = () => {
    setForm(EMPTY_FORM);
    setFormError(null);
  };

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!ready) return;
    setSubmitting(true);
    setFormError(null);
    setNotice(null);
    try {
      const name = form.name.trim();
      if (form.key) {
        await updateUser(form.key, { name, id: form.id, password: form.password });
        setNotice(
          form.id || form.password
            ? `${name} 님의 정보를 바꿨습니다. 아이디나 비밀번호를 바꿔 그 사용자는 다시 로그인해야 합니다.`
            : `${name} 님의 이름을 바꿨습니다.`
        );
      } else {
        await addUser(form.id, name, form.password);
        setNotice(`${name} 님을 추가했습니다.`);
      }
      setForm(EMPTY_FORM);
      await load();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  };

  const remove = async (user: UserEntry) => {
    setDeleting(true);
    setNotice(null);
    setFormError(null);
    try {
      await deleteUser(user.key);
      setConfirmDelete(null);
      if (form.key === user.key) setForm(EMPTY_FORM);
      setNotice(`${user.name} 님을 삭제했습니다.`);
      await load();
    } catch (err) {
      setFormError(`삭제하지 못했습니다: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setDeleting(false);
    }
  };

  const field = (key: 'name' | 'id' | 'password' | 'confirm') => ({
    value: form[key],
    onChange: (e: React.ChangeEvent<HTMLInputElement>) => setForm(f => ({ ...f, [key]: e.target.value })),
    disabled: busy,
  });

  return (
    <div className="users-dialog-backdrop" onMouseDown={e => e.target === e.currentTarget && !busy && onClose()}>
      <div className="users-dialog" role="dialog" aria-modal="true" aria-label="사용자 관리">
        <header className="users-dialog-header">
          <strong>사용자 관리</strong>
          <button className="btn-icon" onClick={onClose} disabled={busy} title="닫기 (Esc)" aria-label="닫기">
            <Icon name="close" />
          </button>
        </header>

        <div className="users-dialog-body">
          <p className="users-dialog-help">
            추가한 사용자는 사용자 관리 말고 모든 기능을 쓸 수 있습니다. 아이디 · 비밀번호는 되돌릴 수 없게 저장하므로 여기에도 보이지 않습니다.
            잊어버렸으면 [수정]에서 새로 정해 주세요.
          </p>

          <section aria-label="사용자 목록">
            {loadError && (
              <div className="users-dialog-error" role="alert">
                사용자 목록을 불러오지 못했습니다: {loadError}{' '}
                <button className="btn-text" onClick={() => void load()}>
                  다시 불러오기
                </button>
              </div>
            )}
            {!loadError && users === null && <div className="users-dialog-muted">불러오는 중...</div>}
            {users && users.length === 0 && <div className="users-dialog-muted">추가한 사용자가 없습니다.</div>}
            {users && users.length > 0 && (
              <table className="users-dialog-table">
                <thead>
                  <tr>
                    <th>이름</th>
                    <th>추가</th>
                    <th>마지막 수정</th>
                    <th aria-label="동작" />
                  </tr>
                </thead>
                <tbody>
                  {users.map(user => (
                    <tr key={user.key} className={form.key === user.key ? 'users-dialog-row-editing' : undefined}>
                      <td className="users-dialog-name" title={user.name}>
                        {user.name}
                      </td>
                      <td>{formatDateTime(Date.parse(user.createdAt))}</td>
                      <td>{formatDateTime(Date.parse(user.updatedAt))}</td>
                      <td className="users-dialog-actions">
                        {confirmDelete === user.key ? (
                          <>
                            <span>삭제할까요? (바로 로그아웃됩니다)</span>
                            <button className="btn-text btn-text-danger" onClick={() => void remove(user)} disabled={busy}>
                              {deleting ? '삭제 중...' : '삭제'}
                            </button>
                            <button className="btn-text" onClick={() => setConfirmDelete(null)} disabled={busy}>
                              취소
                            </button>
                          </>
                        ) : (
                          <>
                            <button className="btn-text" onClick={() => startEdit(user)} disabled={busy}>
                              수정
                            </button>
                            <button className="btn-text btn-text-danger" onClick={() => setConfirmDelete(user.key)} disabled={busy}>
                              삭제
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>

          <form className="users-dialog-form" onSubmit={submit}>
            <strong>{editing ? `${users?.find(u => u.key === form.key)?.name ?? ''} 님 수정` : '사용자 추가'}</strong>
            <label className="users-dialog-field">
              <span>
                이름 <em aria-hidden="true">*</em>
              </span>
              <input className="input" ref={nameRef} maxLength={MAX_NAME} required autoComplete="off" {...field('name')} />
            </label>
            <label className="users-dialog-field">
              <span>
                {editing ? '새 아이디 (비우면 그대로)' : '아이디'} {!editing && <em aria-hidden="true">*</em>}
              </span>
              <input className="input" required={!editing} autoComplete="off" spellCheck={false} {...field('id')} />
            </label>
            <label className="users-dialog-field">
              <span>
                {editing ? '새 비밀번호 (비우면 그대로)' : '비밀번호'} {!editing && <em aria-hidden="true">*</em>}
              </span>
              <input className="input" type="password" required={!editing} autoComplete="new-password" {...field('password')} />
            </label>
            <label className="users-dialog-field">
              <span>
                비밀번호 확인 {(!editing || form.password !== '') && <em aria-hidden="true">*</em>}
              </span>
              <input className="input" type="password" required={!editing || form.password !== ''} autoComplete="new-password" {...field('confirm')} />
            </label>
            <div className="users-dialog-muted">아이디: 영문 · 숫자 · . _ @ - 3~32자 (대소문자 구분) · 비밀번호: 8자 이상</div>
            {problem && <div className="users-dialog-warn">{problem}</div>}
            {formError && (
              <div className="users-dialog-error" role="alert">
                {formError}
              </div>
            )}
            {notice && (
              <div className="users-dialog-notice" role="status">
                {notice}
              </div>
            )}
            <div className="users-dialog-buttons">
              {editing && (
                <button type="button" className="btn btn-secondary" onClick={resetForm} disabled={busy}>
                  취소
                </button>
              )}
              <button type="submit" className="btn btn-primary" disabled={!ready}>
                {submitting ? '저장 중...' : editing ? '저장' : '추가'}
              </button>
            </div>
          </form>
        </div>
      </div>
    </div>
  );
};

export default UsersDialog;
