import { useEffect, useState } from "react";
import { AlertTriangle, Power, CreditCard } from "lucide-react";
import { apiFetch, errText } from "../api";
import { PageHeader, Button, Input, Field, Kpi, Spinner, Banner, useAction } from "../components/ui";

export default function SystemPage() {
  const [sub, setSub] = useState(null);
  const [slots, setSlots] = useState("");
  const [err, setErr] = useState("");
  const [phrase, setPhrase] = useState("");
  const [code, setCode] = useState("");
  const [sent, setSent] = useState(false);
  const plan = useAction(), reset = useAction();
  useEffect(() => { apiFetch("/api/subscription").then((s) => { setSub(s); setSlots(String(s.allowedStoreSlots)); }).catch((e) => setErr(errText(e))); }, []);
  const used = sub ? Math.min(100, Math.round((sub.operationalCount / Math.max(1, sub.allowedStoreSlots)) * 100)) : 0;

  const savePlan = () => plan.run(async () => { const s = await apiFetch("/api/subscription", { method: "PUT", body: { allowedStoreSlots: Number(slots) } }); setSub(s?.allowedStoreSlots ? s : { ...sub, allowedStoreSlots: Number(slots) }); }, "Store slots updated.");
  const sendCode = () => reset.run(async () => { await apiFetch("/api/admin/reset/code", { method: "POST" }); setSent(true); }, "A reset code was emailed to your address.");
  const doReset = () => reset.run(async () => { await apiFetch("/api/admin/reset", { method: "POST", body: { code: code.trim(), confirmationPhrase: phrase } }); setSent(false); setCode(""); setPhrase(""); }, "System reset complete.");

  return (
    <>
      <PageHeader title="Billing & system" sub="Store slots on your plan, and the system reset" />
      {err && <Banner kind="err">{err}</Banner>}
      {!sub && !err && <Spinner />}
      {sub && (
        <div className="grid g2" style={{ alignItems: "start" }}>
          <section className="card">
            <div className="card-title row"><CreditCard size={16} aria-hidden="true" />Store slots</div>
            <div className="grid g2" style={{ marginBottom: 16 }}><Kpi label="Allowed" value={sub.allowedStoreSlots} /><Kpi label="In use" value={sub.operationalCount} status={used >= 100 ? "critical" : used >= 80 ? "warn" : ""} /></div>
            <div className="bar-track" aria-hidden="true"><div className="bar-fill" style={{ width: `${used}%` }} /></div>
            <p className="muted" style={{ margin: "8px 0 16px", fontSize: 13 }}>{used}% of your store slots are in use.</p>
            {plan.node}
            <Field label="Allowed store slots" htmlFor="sl"><div className="row"><Input id="sl" type="number" min="1" value={slots} onChange={(e) => setSlots(e.target.value)} style={{ maxWidth: 160 }} /><Button variant="primary" busy={plan.busy} disabled={!slots || Number(slots) === sub.allowedStoreSlots} onClick={savePlan}>Update</Button></div></Field>
          </section>
          <section className="card danger-zone">
            <div className="card-title row" style={{ color: "var(--crit-ink)" }}><AlertTriangle size={18} aria-hidden="true" />Danger zone: system reset</div>
            <p className="muted" style={{ marginBottom: 14, lineHeight: 1.5 }}>Resetting erases system data. We email you a code first. Then enter it and type RESET to confirm. This is only available where the deployment allows it.</p>
            {reset.node}
            {!sent ? <Button variant="danger" icon={Power} busy={reset.busy} onClick={sendCode}>Email reset code</Button> : (
              <div className="kv" style={{ gap: 12 }}>
                <Field label="Code from the email" htmlFor="rc"><Input id="rc" inputMode="numeric" value={code} onChange={(e) => setCode(e.target.value)} /></Field>
                <Field label="Type RESET to confirm" htmlFor="rp"><Input id="rp" placeholder="RESET" value={phrase} onChange={(e) => setPhrase(e.target.value)} /></Field>
                <Button variant="danger" icon={Power} busy={reset.busy} disabled={phrase !== "RESET" || !code.trim()} onClick={() => window.confirm("This erases system data. Continue?") && doReset()}>Reset the system</Button>
              </div>
            )}
          </section>
        </div>
      )}
    </>
  );
}
