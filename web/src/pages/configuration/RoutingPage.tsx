import { Link } from "react-router";
import { Empty, ErrorNotice, Loading } from "../../app/ui";
import { useInhibitionRules, useRouting, type InhibitionRule, type Routing } from "./queries";
import { ConfigurationPage, Pairs } from "./Shell";

type Rule = Routing["rules"][number];

/** How an alert finds its team and its escalation policy. */
export function RoutingPage() {
  const routing = useRouting();
  // A link to an inhibition rule waits for them too: they come apart.
  const inhibitions = useInhibitionRules();
  return (
    <ConfigurationPage title="Routing" query={routing} ready={!inhibitions.isPending}>
      {(data) =>
        data === null ? (
          <>
            <Empty title="No routing">The configuration files have no routing block: alerts are stored, and nobody is notified.</Empty>
            <InhibitionRules />
          </>
        ) : (
          <>
            <p className="muted">
              A new alert is given to the first rule whose conditions it meets, in this order, and to the default route when it meets none. Alerts of one rule that share the grouping labels are
              told about together.
            </p>
            <ol className="rules" aria-label="Rules">
              {data.rules.map((rule, index) => (
                <RuleCard key={rule.name} rule={rule} position={index + 1} />
              ))}
            </ol>
            <section className="card" aria-labelledby="route-default">
              <div className="card-body stack-small">
                <h2 id="route-default">Default route</h2>
                <dl className="facts">
                  <dt>Team</dt>
                  <dd>{data.default.team !== null ? <Link to="/teams">{data.default.team}</Link> : <span className="muted">None</span>}</dd>
                  <dt>Escalation policy</dt>
                  <dd>
                    <Link to="/escalation-policies">{data.default.escalation_policy}</Link>
                  </dd>
                  <dt>Grouped by</dt>
                  <dd>
                    <Grouping by={data.group_by} wait={data.group_wait} interval={data.group_interval} />
                  </dd>
                </dl>
              </div>
            </section>
            <InhibitionRules />
          </>
        )
      }
    </ConfigurationPage>
  );
}

function Grouping({ by, wait, interval }: { by: string[]; wait: string; interval: string }) {
  return (
    <>
      {by.length === 0 ? "Nothing: every alert is told about by itself" : by.map((label) => <code key={label} className="matcher">{label}</code>)}
      <span className="muted">
        {" "}
        · first notification after {wait}, updates every {interval}
      </span>
    </>
  );
}

function RuleCard({ rule, position }: { rule: Rule; position: number }) {
  const id = `rule-${rule.name}`;
  const unconditional = Object.keys(rule.match).length === 0 && Object.keys(rule.match_re).length === 0;
  return (
    <li className="card">
      <section className="card-body stack-small" aria-labelledby={id}>
        <h2 id={id}>
          {position}. {rule.name}
        </h2>
        <dl className="facts">
          <dt>When</dt>
          <dd>
            {unconditional && "Every alert"}
            <Pairs pairs={rule.match} /> <Pairs pairs={rule.match_re} operator="=~" />
          </dd>
          <dt>Team</dt>
          <dd>{rule.team !== null ? <Link to="/teams">{rule.team}</Link> : <span className="muted">None</span>}</dd>
          <dt>Service</dt>
          <dd>{rule.service ?? <span className="muted">None</span>}</dd>
          <dt>Escalation policy</dt>
          <dd>
            <Link to="/escalation-policies">{rule.escalation_policy}</Link>
          </dd>
          <dt>Grouped by</dt>
          <dd>
            <Grouping by={rule.group_by} wait={rule.group_wait} interval={rule.group_interval} />
          </dd>
        </dl>
      </section>
    </li>
  );
}

/** The inhibition rules: which open alerts hold back which. */
function InhibitionRules() {
  const rules = useInhibitionRules();
  return (
    <section className="stack-small" aria-labelledby="inhibition-rules">
      <h2 id="inhibition-rules">Inhibition rules</h2>
      {rules.data === undefined && rules.isPending && <Loading />}
      {rules.data === undefined && rules.isError && <ErrorNotice error={rules.error} onRetry={() => void rules.refetch()} />}
      {rules.data !== undefined &&
        (rules.data.inhibition_rules.length === 0 ? (
          <p className="muted">The configuration files define none: no alert holds back another.</p>
        ) : (
          <>
            <p className="muted">While an open alert meets a rule&apos;s source, the alerts that meet its target and share its labels are held back: nobody is paged for them.</p>
            {rules.data.inhibition_rules.map((rule) => (
              <InhibitionCard key={rule.name} rule={rule} />
            ))}
          </>
        ))}
    </section>
  );
}

function InhibitionCard({ rule }: { rule: InhibitionRule }) {
  const id = `inhibition-${rule.name}`;
  return (
    <section className="card" aria-labelledby={id}>
      <div className="card-body stack-small">
        <h3 id={id}>{rule.name}</h3>
        <dl className="facts">
          <dt>Source</dt>
          <dd>
            <Pairs pairs={rule.source.match} /> <Pairs pairs={rule.source.match_re} operator="=~" />
          </dd>
          <dt>Holds back</dt>
          <dd>
            <Pairs pairs={rule.target.match} /> <Pairs pairs={rule.target.match_re} operator="=~" />
          </dd>
          <dt>Sharing</dt>
          <dd>{rule.equal.length === 0 ? <span className="muted">Nothing: any alert that meets the target</span> : rule.equal.map((label) => <code key={label} className="matcher">{label}</code>)}</dd>
        </dl>
      </div>
    </section>
  );
}
