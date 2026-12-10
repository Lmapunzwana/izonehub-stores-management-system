import { useState, useRef, useEffect } from "react";
import { useNavigate, useLocation, useSearchParams } from "react-router-dom";
import { Mail } from "lucide-react";
import { apiFetch, API_BASE, errText } from "../api";
import { useAppData } from "../context/AppDataContext";
import { Button, Banner, Field } from "../components/ui";
import { Logo } from "../components/Layout";

const Google = () => <svg width="20" height="20" viewBox="0 0 48 48" aria-hidden="true"><path fill="#EA4335" d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z" /><path fill="#4285F4" d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 7.09-10.36 7.09-17.65z" /><path fill="#FBBC05" d="M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 3.88.92 7.54 2.56 10.78l7.97-6.19z" /><path fill="#34A853" d="M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.15 1.45-4.92 2.3-8.16 2.3-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z" /></svg>;
const Microsoft = () => <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true"><rect width="8.5" height="8.5" fill="#f25022" /><rect x="9.5" width="8.5" height="8.5" fill="#7fba00" /><rect y="9.5" width="8.5" height="8.5" fill="#00a4ef" /><rect x="9.5" y="9.5" width="8.5" height="8.5" fill="#ffb900" /></svg>;

// Failures from the sign-in redirects, see docs/FRONTEND_CHANGES.md: FRONTEND_URL/login?error=...
const LOGIN_ERRORS = {
  not_invited: "That account has not been invited. Ask an administrator to invite you.",
  invalid_token: "That sign-in link has expired or was already used. Request a new code.",
};

export default function LoginPage() {
  const { refreshAll, user } = useAppData();
  const navigate = useNavigate();
  const location = useLocation();
  const [params] = useSearchParams();
  const [step, setStep] = useState("email");
  const [email, setEmail] = useState("");
  const [digits, setDigits] = useState(["", "", "", "", "", ""]);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState(() => (params.get("error") ? { kind: "err", text: LOGIN_ERRORS[params.get("error")] || "Sign-in failed. Please try again." } : null));
  const [cooldown, setCooldown] = useState(0);
  const boxes = useRef([]);
  const to = location.state?.from?.pathname || "/";

  useEffect(() => { if (user) navigate(to, { replace: true }); }, [user]); // eslint-disable-line
  useEffect(() => { if (cooldown <= 0) return; const t = setTimeout(() => setCooldown(cooldown - 1), 1000); return () => clearTimeout(t); }, [cooldown]);

  const emailOk = /^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email.trim());
  const code = digits.join("");

  async function requestCode(e) {
    e?.preventDefault();
    if (!emailOk || busy) return;
    setBusy(true); setMsg(null);
    try {
      await apiFetch("/api/auth/otp/request", { method: "POST", body: { email: email.trim() } });
      setStep("code"); setCooldown(30); setDigits(["", "", "", "", "", ""]);
      setTimeout(() => boxes.current[0]?.focus(), 50);
    } catch (err) { setMsg({ kind: "err", text: errText(err) }); } finally { setBusy(false); }
  }
  async function verify(e) {
    e?.preventDefault();
    if (code.length !== 6 || busy) return;
    setBusy(true); setMsg(null);
    try {
      await apiFetch("/api/auth/otp/verify", { method: "POST", body: { email: email.trim(), code } });
      await refreshAll();
      navigate(to, { replace: true });
    } catch (err) { setMsg({ kind: "err", text: errText(err) }); setDigits(["", "", "", "", "", ""]); boxes.current[0]?.focus(); } finally { setBusy(false); }
  }
  const setDigit = (i, v) => {
    const d = v.replace(/\D/g, "");
    if (d.length > 1) { const n = d.slice(0, 6).split(""); setDigits([...n, ...Array(6 - n.length).fill("")]); boxes.current[Math.min(n.length, 5)]?.focus(); return; } // paste
    const n = [...digits]; n[i] = d; setDigits(n);
    if (d && i < 5) boxes.current[i + 1]?.focus();
  };
  const sso = (p) => { window.location.href = `${API_BASE}/api/auth/oidc/${p}/start`; };

  return (
    <div className="login">
      <div className="login-art">
        <svg width="236" height="160" viewBox="0 0 236 160" aria-hidden="true"><g transform="translate(44 0) skewX(-22)">
          {[[0, 0, 0], [52, 0, 0], [104, 0, 1], [0, 46, 1], [52, 46, 1], [104, 46, 0], [0, 92, 0], [52, 92, 1], [104, 92, 1]].map(([x, y, g]) => <rect key={`${x}${y}`} x={x} y={y} width="44" height="38" rx="6" fill={g ? "#25b235" : "#2a3bb5"} />)}
        </g></svg>
        <div>
          <div style={{ color: "#25b235", fontWeight: 600, letterSpacing: ".08em", textTransform: "uppercase" }}>New Sahara Ventures</div>
          <div style={{ fontSize: 32, fontWeight: 700, lineHeight: 1.2, marginTop: 12 }}>Stores Management System</div>
          <div style={{ color: "#b4bfcf", marginTop: 12, fontSize: 16 }}>Redefining Clean Energy Engineering..</div>
        </div>
      </div>
      <main className="login-form">
        {step === "email" ? (
          <form className="login-inner" onSubmit={requestCode} noValidate>
            <div><h1 style={{ fontSize: 28 }}>Sign in</h1><p className="muted" style={{ marginTop: 8 }}>We email you a 6-digit code. No password needed.</p></div>
            {msg && <Banner kind={msg.kind}>{msg.text}</Banner>}
            <Field label="Work email" htmlFor="email">
              <div className="input-icon"><Mail size={20} aria-hidden="true" /><input id="email" className="input" type="email" autoComplete="email" placeholder="name@company.com" value={email} onChange={(e) => setEmail(e.target.value)} style={{ height: 48 }} /></div>
            </Field>
            <Button variant="primary" className="block" style={{ height: 48 }} type="submit" disabled={!emailOk} busy={busy}>Send sign-in code</Button>
            <div className="or"><span />or<span /></div>
            <Button type="button" className="block" style={{ height: 48 }} onClick={() => sso("google")}><Google />Continue with Google</Button>
            <Button type="button" className="block" style={{ height: 48 }} onClick={() => sso("microsoft")}><Microsoft />Continue with Microsoft</Button>
            <p className="muted" style={{ fontSize: 13 }}>Access is by invitation only. Not invited yet? Ask your administrator.</p>
          </form>
        ) : (
          <form className="login-inner" style={{ width: 440 }} onSubmit={verify}>
            <div className="row"><Logo /><b style={{ color: "#2a3bb5" }}>NSV Stores</b></div>
            <div><h1 style={{ fontSize: 28 }}>Check your email</h1><p className="muted" style={{ marginTop: 8, lineHeight: 1.5 }}>If <b style={{ color: "#0f172a" }}>{email}</b> has been invited, a 6-digit code is on its way. It expires in a few minutes.</p></div>
            {msg && <Banner kind={msg.kind}>{msg.text}</Banner>}
            <Field label="Sign-in code">
              <div className="code-row">{digits.map((d, i) => <input key={i} ref={(el) => (boxes.current[i] = el)} className={`code-box ${d ? "f" : ""}`} inputMode="numeric" autoComplete={i === 0 ? "one-time-code" : "off"} aria-label={`Digit ${i + 1}`} value={d} onChange={(e) => setDigit(i, e.target.value)} onKeyDown={(e) => { if (e.key === "Backspace" && !d && i > 0) boxes.current[i - 1]?.focus(); }} />)}</div>
            </Field>
            <Button variant="primary" className="block" style={{ height: 48 }} type="submit" disabled={code.length !== 6} busy={busy}>Verify and sign in</Button>
            <Banner kind="ok">The email also has a sign-in link. Opening it signs you in on this device.</Banner>
            <div className="row" style={{ justifyContent: "space-between" }}>
              <Button type="button" size="sm" disabled={cooldown > 0 || busy} onClick={requestCode}>{cooldown > 0 ? `Resend code in ${cooldown}s` : "Resend code"}</Button>
              <Button type="button" size="sm" onClick={() => { setStep("email"); setMsg(null); }}>Use a different email</Button>
            </div>
          </form>
        )}
      </main>
    </div>
  );
}
