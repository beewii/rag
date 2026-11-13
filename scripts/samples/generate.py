#!/usr/bin/env python3
"""Generate the fictional sample documents of the development sources.

Every person, company, identifier and figure here is invented. Emails use the
reserved example.com and example.org domains, phone numbers the ranges ARCEP
reserves for fiction (01 99 00, 06 39 98), and IBAN, SIRET and social
security numbers are made up, with valid check digits so that detectors
recognize them. IBANs use bank codes no French bank holds (99xxx) and BICs
of no bank, so none can be a real account. The documents are meant to look like what an organization
stores: HR files, interviews, minutes, procedures and protocols, some of them
holding personal and special-category data (health, union membership,
political opinions).

Run it from the repository root; it needs LibreOffice (soffice), poppler
(pdftoppm) and ImageMagick (magick). It rewrites scripts/samples/s3 and
scripts/samples/smb, which the development entrypoints copy into the
documents bucket and share. Development only.
"""

import csv
import html
import io
import pathlib
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parent
TARGETS = {"s3": ROOT / "s3", "smb": ROOT / "smb"}


# --- Fictional identifiers, with valid check digits ------------------------

def luhn_complete(digits: str) -> str:
    """Append the Luhn digit that makes digits valid."""
    total = 0
    for i, d in enumerate(reversed(digits)):
        n = int(d)
        if i % 2 == 0:
            n *= 2
            if n > 9:
                n -= 9
        total += n
    return digits + str((10 - total % 10) % 10)


def siret(siren8: str, nic4: str) -> str:
    siren = luhn_complete(siren8)
    full = luhn_complete(siren + nic4)
    return f"{full[0:3]} {full[3:6]} {full[6:9]} {full[9:14]}"


def iban_fr(bank: str, branch: str, account: str) -> str:
    rib_key = 97 - ((89 * int(bank) + 15 * int(branch) + 3 * int(account)) % 97)
    bban = f"{bank}{branch}{account}{rib_key:02d}"
    check = 98 - int(bban + "152700") % 97
    raw = f"FR{check:02d}{bban}"
    return " ".join(raw[i:i + 4] for i in range(0, len(raw), 4))


def nir(sex: str, year: str, month: str, dept: str, commune: str, order: str) -> str:
    base = sex + year + month + dept + commune + order
    key = 97 - int(base) % 97
    return f"{sex} {year} {month} {dept} {commune} {order} {key:02d}"


COMPANY = "Tilleul & Associés SAS"
COMPANY_SIRET = siret("41287365", "0021")
CLINIC = "Clinique des Glycines"


# --- People ------------------------------------------------------------------

PEOPLE = [
    # first, last, email, phone, NIR parts, IBAN parts, job, salary
    ("Camille", "Durandeau", "1", "88", "04", "69", "381", "042", "99001", "01234", "00012345678", "Chargée de recrutement", 3150),
    ("Yanis", "Belkacem", "1", "92", "11", "13", "055", "117", "99002", "01005", "00987654321", "Développeur back-end", 3900),
    ("Margaux", "Lefebvre-Ruiz", "2", "85", "07", "75", "112", "208", "99003", "00201", "00456789123", "Responsable qualité", 4200),
    ("Thibault", "Ngoma", "1", "79", "02", "33", "063", "091", "99004", "10021", "00321654987", "Technicien support", 2650),
    ("Inès", "Carvalho", "2", "95", "09", "44", "109", "330", "99005", "90000", "00741852963", "Assistante de direction", 2800),
    ("Hugo", "Marchetti", "1", "83", "12", "06", "088", "014", "99006", "02998", "00159753486", "Directeur administratif", 5600),
    ("Léa", "Vasseur", "2", "90", "05", "59", "350", "276", "99007", "02145", "00852963741", "Infirmière coordinatrice", 3050),
    ("Mamadou", "Traoré", "1", "87", "03", "93", "066", "152", "99008", "00001", "00963852741", "Agent logistique", 2300),
]


def person(index):
    first, last, sex, year, month, dept, commune, order, bank, branch, account, job, salary = PEOPLE[index]
    slug = (first + "." + last).lower()
    for a, b in (("é", "e"), ("è", "e"), ("ï", "i"), ("ô", "o"), ("ç", "c"), (" ", "-")):
        slug = slug.replace(a, b)
    return {
        "first": first, "last": last, "name": f"{first} {last}", "email": f"{slug}@example.com",
        "phone": f"06 39 98 {10 + index:02d} {40 + index * 3:02d}",
        "nir": nir(sex, year, month, dept, commune, order), "iban": iban_fr(bank, branch, account),
        "job": job, "salary": salary,
    }


# --- Writers -------------------------------------------------------------------

def write(target: str, path: str, content: str):
    file = TARGETS[target] / path
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(content, encoding="utf-8")


def write_csv(target: str, path: str, rows, delimiter=","):
    buffer = io.StringIO()
    csv.writer(buffer, delimiter=delimiter, lineterminator="\n").writerows(rows)
    write(target, path, buffer.getvalue())


STYLE = """<style>
body { font-family: 'DejaVu Sans', Arial, sans-serif; font-size: 11pt; line-height: 1.4; }
h1 { font-size: 18pt; } h2 { font-size: 14pt; } h3 { font-size: 12pt; }
table { border-collapse: collapse; } td, th { border: 1px solid #555; padding: 3pt 6pt; }
.small { font-size: 9pt; color: #444; }
</style>"""

PAGE_BREAK = '<p style="page-break-before: always"></p>'


def document(title: str, body: str) -> str:
    return f"<!doctype html><html lang=\"fr\"><head><meta charset=\"utf-8\"><title>{html.escape(title)}</title>{STYLE}</head><body>{body}</body></html>"


def table(rows) -> str:
    head, *rest = rows
    out = "<table><tr>" + "".join(f"<th>{html.escape(str(c))}</th>" for c in head) + "</tr>"
    for row in rest:
        out += "<tr>" + "".join(f"<td>{html.escape(str(c))}</td>" for c in row) + "</tr>"
    return out + "</table>"


def soffice(source: pathlib.Path, extension: str, filter_name: str, infilter: str, outdir: pathlib.Path) -> pathlib.Path:
    arguments = ["soffice", "--headless", "--norestore", "--convert-to", f"{extension}:{filter_name}", "--outdir", str(outdir)]
    if infilter:
        arguments.append(f"--infilter={infilter}")
    subprocess.run(arguments + [str(source)], check=True, capture_output=True)
    return outdir / (source.stem + "." + extension)


FORMATS = {
    "docx": ("docx", "MS Word 2007 XML"),
    "odt": ("odt", "writer8"),
    "pdf": ("pdf", "writer_pdf_Export"),
    "doc": ("doc", "MS Word 97"),
}


def office(target: str, path: str, title: str, body: str, work: pathlib.Path):
    """Write an HTML source and convert it to the format of path."""
    destination = TARGETS[target] / path
    extension = destination.suffix[1:]
    source = work / (destination.stem + ".html")
    source.write_text(document(title, body), encoding="utf-8")
    name, filter_name = FORMATS[extension]
    produced = soffice(source, name, filter_name, "HTML (StarWriter)", work)
    destination.parent.mkdir(parents=True, exist_ok=True)
    shutil.move(produced, destination)


def spreadsheet(target: str, path: str, rows, work: pathlib.Path):
    destination = TARGETS[target] / path
    source = work / (destination.stem + ".csv")
    with source.open("w", encoding="utf-8", newline="") as handle:
        csv.writer(handle).writerows(rows)
    produced = soffice(source, "xlsx", "Calc MS Excel 2007 XML", "CSV:44,34,76,1", work)
    destination.parent.mkdir(parents=True, exist_ok=True)
    shutil.move(produced, destination)


def scan(target: str, path: str, title: str, body: str, work: pathlib.Path, skew: float):
    """Render a document, then rebuild it from page images as a scanner
    would: an image per page, slightly skewed and noisy, no text layer. A
    .png or .jpg path keeps the first page only."""
    destination = TARGETS[target] / path
    source = work / (destination.stem + "-source.html")
    source.write_text(document(title, body), encoding="utf-8")
    pdf = soffice(source, "pdf", "writer_pdf_Export", "HTML (StarWriter)", work)
    prefix = work / (destination.stem + "-page")
    subprocess.run(["pdftoppm", "-r", "110", "-gray", "-png", str(pdf), str(prefix)], check=True)
    pages = sorted(work.glob(destination.stem + "-page*.png"))
    scanned = []
    for i, page in enumerate(pages):
        out = work / f"{destination.stem}-scan-{i}.jpg"
        subprocess.run(["magick", str(page), "-background", "white", "-rotate", str(skew if i % 2 == 0 else -skew / 2),
                        "-attenuate", "0.25", "+noise", "Gaussian", "-blur", "0x0.4", "-quality", "55", str(out)], check=True)
        scanned.append(out)
    destination.parent.mkdir(parents=True, exist_ok=True)
    if destination.suffix == ".pdf":
        subprocess.run(["magick", *map(str, scanned), "-density", "110", "-units", "PixelsPerInch", str(destination)], check=True)
    elif destination.suffix == ".png":
        subprocess.run(["magick", str(scanned[0]), "-colors", "64", str(destination)], check=True)
    else:
        shutil.copy(scanned[0], destination)


# --- Content -----------------------------------------------------------------

def hr_files(work):
    people = [person(i) for i in range(len(PEOPLE))]
    write_csv("s3", "rh/salaires-2026-10.csv",
              [["matricule", "nom", "prenom", "email", "poste", "salaire_brut_mensuel", "numero_securite_sociale", "iban"]] +
              [[f"TA-{1040 + i}", p["last"].upper(), p["first"], p["email"], p["job"], p["salary"], p["nir"], p["iban"]] for i, p in enumerate(people)],
              delimiter=";")
    write_csv("s3", "rh/arrets-maladie-2026.csv", [
        ["matricule", "nom", "debut", "fin", "motif_declare", "medecin_traitant", "temps_partiel_therapeutique"],
        ["TA-1041", "BELKACEM", "2026-02-03", "2026-02-17", "lombalgie aiguë", "Dr Agathe Morel", "non"],
        ["TA-1043", "NGOMA", "2026-03-10", "2026-05-02", "épuisement professionnel (burn-out)", "Dr Samuel Petit", "oui, 50 % jusqu'au 2026-06-30"],
        ["TA-1044", "CARVALHO", "2026-06-01", "2026-09-20", "congé pathologique lié à la grossesse", "Dr Agathe Morel", "non"],
        ["TA-1047", "TRAORÉ", "2026-09-15", "2026-09-19", "suivi diabète de type 1, hospitalisation de jour", "Dr Hélène Roux", "non"],
    ])
    write_csv("smb", "hr/contacts-urgence.csv", [
        ["salarie", "contact", "lien", "telephone", "informations_medicales_utiles"],
        [people[0]["name"], "Julien Durandeau", "conjoint", "01 99 00 21 07", "allergie à la pénicilline"],
        [people[3]["name"], "Aline Ngoma", "mère", "01 99 00 34 18", "asthme, inhalateur dans le casier 12"],
        [people[6]["name"], "Pauline Vasseur", "sœur", "06 39 98 77 02", ""],
        [people[7]["name"], "Awa Traoré", "conjointe", "06 39 98 51 64", "diabète de type 1, kit glucagon au poste de garde"],
    ])
    write_csv("smb", "hr/visites-medicales-2026.csv", [
        ["salarie", "type_visite", "date", "medecin_du_travail", "avis", "amenagement"],
        [people[1]["name"], "périodique", "2026-01-22", "Dr Claire Fontaine", "apte", ""],
        [people[3]["name"], "reprise", "2026-05-04", "Dr Claire Fontaine", "apte avec aménagement", "mi-temps thérapeutique, pas d'astreinte"],
        [people[4]["name"], "reprise après maternité", "2026-09-28", "Dr Claire Fontaine", "apte", "poste assis, pauses régulières"],
        [people[7]["name"], "périodique", "2026-10-06", "Dr Claire Fontaine", "apte avec réserves", "éviter le travail de nuit isolé (RQTH)"],
    ])
    write("smb", "hr/onboarding.md", "# Onboarding\n\nNew employees receive their laptop on the first day.\n")
    write("smb", "hr/leave.md", "# Leave policy\n\nEach employee has 25 days of paid leave per year.\n")
    write("smb", "hr/fiche-candidat-cdi-support.md",
          f"# Fiche candidat : technicien support N2\n\n"
          f"- Candidat : Romain Esposito, né le 14/03/1991\n- Email : romain.esposito@example.org\n- Téléphone : 06 39 98 63 21\n"
          f"- Adresse : 12 rue des Lilas, 69007 Lyon\n- Prétentions salariales : 2 700 € brut mensuel\n\n"
          f"## Notes de l'entretien\n\nBonne connaissance de Linux et des réseaux. A mentionné une reconnaissance de la qualité de "
          f"travailleur handicapé (RQTH) et souhaite un poste sans port de charges.\n\n"
          f"Ne pas tenir compte de sa situation familiale (trois enfants), mentionnée spontanément.\n\n"
          f"## Décision\n\nSecond entretien proposé avec {people[5]['name']}.\n")

    camille, yanis = people[0], people[1]
    office("s3", "rh/entretiens/entretien-annuel-yanis-belkacem-2026.docx", "Entretien annuel 2026", f"""
<h1>Entretien annuel d'évaluation 2026</h1>
<p><b>Salarié :</b> {yanis['name']}, {yanis['job']} (matricule TA-1041)<br>
<b>Manager :</b> Margaux Lefebvre-Ruiz<br><b>Date :</b> 18 novembre 2026<br><b>Contact :</b> {yanis['email']}, {yanis['phone']}</p>
<h2>Bilan de l'année</h2>
<p>Yanis a livré la refonte de l'API de facturation et encadré deux stagiaires. Il a signalé une charge de travail élevée au
deuxième trimestre. Son arrêt de deux semaines en février (lombalgie) a décalé la mise en production de trois semaines.</p>
<h2>Objectifs 2027</h2>
<ul><li>Mettre en place la supervision des traitements de nuit.</li><li>Obtenir la certification sécurité interne.</li>
<li>Réduire de moitié les incidents de niveau 2.</li></ul>
<h2>Souhaits du salarié</h2>
<p>Passer à quatre jours de télétravail par mois supplémentaires. Il précise être élu au CSE sur la liste du Syndicat des
Salariés Unis (SSU) et demande que ses heures de délégation soient prises en compte dans ses objectifs.</p>
<h2>Rémunération</h2>
<p>Proposition d'augmentation : 4 %, soit {round(yanis['salary'] * 1.04)} € brut mensuel. Virement sur le compte {yanis['iban']}.</p>
<p class="small">Document confidentiel, ressources humaines.</p>""", work)

    office("s3", "rh/entretiens/compte-rendu-recrutement-chargee-qualite.odt", "Compte rendu de recrutement", f"""
<h1>Compte rendu d'entretien de recrutement</h1>
<p><b>Poste :</b> chargée qualité (CDI)<br><b>Candidate :</b> Sofia Brunet-Kaya, sofia.brunet-kaya@example.org, 01 99 00 48 15<br>
<b>Jury :</b> {camille['name']}, Margaux Lefebvre-Ruiz<br><b>Date :</b> 7 octobre 2026</p>
<h2>Parcours</h2>
<p>Huit ans d'expérience en laboratoire d'analyses médicales, dont quatre comme responsable des audits ISO 15189.</p>
<h2>Points forts</h2><ul><li>Maîtrise des audits et des plans d'action.</li><li>Pédagogie, animation de formations.</li></ul>
<h2>Points d'attention</h2>
<p>A demandé si le poste était compatible avec un traitement suivi pour une sclérose en plaques ; réponse : aménagement possible
après avis de la médecine du travail. Cette information ne doit pas intervenir dans la décision.</p>
<h2>Avis du jury</h2><p>Favorable. Salaire proposé : 3 300 € brut mensuel.</p>""", work)

    rows = [["Matricule", "Nom", "Poste", "Entrée", "Contrat"]] + [
        [f"TA-{1040 + i}", p["name"], p["job"], f"20{14 + i}-0{1 + i % 9}-01", "CDI" if i % 3 else "CDD"] for i, p in enumerate(people)]
    office("s3", "rh/registre-unique-du-personnel.pdf", "Registre unique du personnel", f"""
<h1>Registre unique du personnel</h1><p>{COMPANY}, SIRET {COMPANY_SIRET}</p>{table(rows)}
{PAGE_BREAK}<h2>Mouvements 2026</h2>
<p>Entrées : 3. Sorties : 1 (rupture conventionnelle, Thomas Girard, 2026-04-30).</p>
<p>Le registre est tenu à la disposition de l'inspection du travail et du CSE.</p>
{PAGE_BREAK}<h2>Annexe : numéros de sécurité sociale</h2>{table([["Nom", "NIR"]] + [[p["name"], p["nir"]] for p in people])}""", work)


def finance_files(work):
    suppliers = [
        ("Papeterie du Rhône SARL", siret("50312847", "0018"), iban_fr("99012", "00819", "00010736209"), "EXPAFRP1XXX", "commandes@example.com"),
        ("Nettoyage Pro Services", siret("81946027", "0031"), iban_fr("99013", "07300", "00020591801"), "EXPBFRP2XXX", "facturation@example.org"),
        ("InfoGérance Alpes SAS", siret("79120543", "0012"), iban_fr("99014", "00400", "60412387003"), "EXPCFRP3XXX", "compta@example.net"),
        ("Traiteur Les Saisons", siret("43567812", "0027"), iban_fr("99015", "00001", "08001234567"), "EXPDFRP4XXX", "contact@example.com"),
    ]
    write_csv("s3", "finance/fournisseurs.csv", [["raison_sociale", "siret", "iban", "bic", "contact"]] + [list(s) for s in suppliers])
    write_csv("s3", "finance/notes-de-frais-2026-t3.csv", [
        ["date", "salarie", "categorie", "montant_eur", "justificatif", "commentaire"],
        ["2026-07-08", "Hugo Marchetti", "train", "142.60", "oui", "Lyon - Paris, rendez-vous avocat (dossier prud'hommes Girard)"],
        ["2026-07-21", "Margaux Lefebvre-Ruiz", "repas", "38.90", "oui", "audit fournisseur"],
        ["2026-08-30", "Yanis Belkacem", "matériel", "89.00", "non", "clavier ergonomique, prescription du médecin du travail"],
        ["2026-09-12", "Inès Carvalho", "taxi", "27.40", "oui", "retour de rendez-vous médical prénatal"],
    ])
    papeterie = suppliers[0]
    office("s3", "finance/factures/facture-2026-0042.pdf", "Facture 2026-0042", f"""
<h1>Facture n° 2026-0042</h1>
<p><b>{papeterie[0]}</b><br>4 quai des Imprimeurs, 69002 Lyon<br>SIRET {papeterie[1]}<br>TVA intracommunautaire FR32{papeterie[1].replace(' ', '')[:9]}</p>
<p><b>Client :</b> {COMPANY}, 18 avenue des Tilleuls, 69006 Lyon, SIRET {COMPANY_SIRET}</p>
{table([["Désignation", "Quantité", "Prix unitaire HT", "Total HT"], ["Ramettes A4 80 g", "40", "4,20 €", "168,00 €"],
        ["Classeurs à levier", "25", "2,90 €", "72,50 €"], ["Enveloppes C4", "500", "0,11 €", "55,00 €"]])}
<p>Total HT : 295,50 € — TVA 20 % : 59,10 € — <b>Total TTC : 354,60 €</b></p>
<p>Règlement par virement à 30 jours : IBAN {papeterie[2]}, BIC {papeterie[3]}.</p>""", work)
    spreadsheet("s3", "finance/budget-previsionnel-2027.xlsx", [
        ["poste", "2026_realise", "2027_prevu"], ["Masse salariale", "1840000", "1915000"], ["Locaux", "212000", "218000"],
        ["Informatique", "96000", "120000"], ["Formation", "31000", "45000"]], work)


def minutes_files(work):
    office("s3", "comptes-rendus/cse-2026-10.docx", "Procès-verbal CSE octobre 2026", f"""
<h1>Procès-verbal de la réunion ordinaire du CSE</h1>
<p><b>Date :</b> 15 octobre 2026<br><b>Présents :</b> Hugo Marchetti (président), Yanis Belkacem (secrétaire, élu SSU),
Léa Vasseur (élue SSU), Thibault Ngoma (élu sans étiquette), Inès Carvalho (représentante de proximité)</p>
<h2>1. Approbation du procès-verbal de septembre</h2><p>Approuvé à l'unanimité.</p>
<h2>2. Situation des arrêts de travail</h2>
<p>La direction présente une hausse des arrêts longs. Les élus demandent qu'aucun nom ne soit cité ; un cas d'épuisement
professionnel au support est néanmoins évoqué par le président, ce que les élus contestent.</p>
<h2>3. Télétravail</h2><p>Proposition d'un accord à deux jours par semaine. Vote reporté.</p>
<h2>4. Questions diverses</h2>
<p>Thibault Ngoma informe le comité de sa candidature aux élections municipales sur la liste « Écologie et Solidarité
du 6e » et demande des autorisations d'absence. La direction rappelle le cadre légal.</p>
<p class="small">Prochaine réunion : 19 novembre 2026.</p>""", work)
    write("s3", "comptes-rendus/comite-direction-2026-09.md",
          "# Comité de direction du 22 septembre 2026\n\n"
          "Présents : Hugo Marchetti, Margaux Lefebvre-Ruiz, Inès Carvalho (secrétariat).\n\n"
          "## Décisions\n\n- Gel des embauches au support jusqu'en janvier.\n- Lancement de l'audit qualité ISO 9001 en novembre.\n"
          "- Le litige prud'homal avec Thomas Girard (ex-salarié) est confié au cabinet Morel & Associés.\n\n"
          "## Points sensibles\n\nLa demande de mutation de Léa Vasseur, liée à la maladie de son père, est acceptée sur le principe.\n")


def policies_files(work):
    write("s3", "policies/travel.md", "# Travel policy\n\nBook trains for trips under four hours.\nExpenses are filed within 30 days.\n")
    write("s3", "policies/security.md", "# Security policy\n\nEvery laptop uses full-disk encryption.\nPasswords are never shared.\n")
    write("s3", "reports/2026/q3.txt", "Quarterly report, third quarter 2026.\nRevenue grew by 12 percent.\n")
    write("s3", "reports/2026/q4.txt", "Quarterly report, fourth quarter 2026.\nTwo new customers signed.\n")
    office("s3", "policies/politique-de-confidentialite.pdf", "Politique de confidentialité", f"""
<h1>Politique de protection des données personnelles</h1>
<p>{COMPANY} (SIRET {COMPANY_SIRET}) traite les données de ses salariés, candidats, clients et fournisseurs.
Délégué à la protection des données : Inès Carvalho, dpo@example.com, 01 99 00 10 10.</p>
<h2>1. Données traitées</h2><p>Identité, coordonnées, données de paie, données de santé strictement nécessaires
(arrêts de travail, aptitude), appartenance syndicale des élus pour la gestion des heures de délégation.</p>
<h2>2. Durées de conservation</h2>{table([["Catégorie", "Durée"], ["Dossier salarié", "5 ans après le départ"],
    ["Bulletins de paie", "50 ans"], ["Candidatures non retenues", "2 ans"], ["Vidéosurveillance", "30 jours"]])}
{PAGE_BREAK}<h2>3. Droits des personnes</h2><p>Accès, rectification, effacement, limitation, opposition et portabilité,
par écrit au délégué à la protection des données. Réclamation possible auprès de la CNIL.</p>
<h2>4. Sous-traitants</h2><p>InfoGérance Alpes SAS (hébergement), Paie Express (paie). Aucun transfert hors de l'Union européenne.</p>
{PAGE_BREAK}<h2>5. Sécurité</h2><p>Chiffrement des postes, authentification forte, journalisation des accès aux dossiers RH.</p>""", work)
    office("s3", "policies/charte-informatique.odt", "Charte informatique", """
<h1>Charte d'utilisation des moyens informatiques</h1>
<h2>Principes</h2><p>Les outils sont fournis pour un usage professionnel ; un usage personnel raisonnable est toléré.</p>
<h2>Mots de passe</h2><p>Au moins 14 caractères, gestionnaire de mots de passe obligatoire, jamais partagés.</p>
<h2>Contrôles</h2><p>Les journaux de connexion sont conservés un an et ne sont consultés qu'en cas d'incident, en présence
d'un élu du CSE.</p>""", work)
    office("s3", "policies/archives/ancienne-charte-2019.doc", "Charte 2019", """
<h1>Charte informatique (version 2019)</h1><p>Version remplacée par la charte de 2026. Conservée pour archive.</p>""", work)


def scans(work):
    worker = person(3)
    scan("s3", "scans/contrat-de-travail-signe-ngoma.pdf", "Contrat de travail", f"""
<h1>Contrat de travail à durée indéterminée</h1>
<p>Entre {COMPANY}, SIRET {COMPANY_SIRET}, représentée par Hugo Marchetti, et {worker['name']}, né le 2 février 1979,
numéro de sécurité sociale {worker['nir']}, demeurant 5 impasse des Mûriers, 69100 Villeurbanne.</p>
<h2>Article 1 : fonctions</h2><p>{worker['job']}, statut employé, coefficient 240.</p>
<h2>Article 2 : rémunération</h2><p>{worker['salary']} € brut mensuel, versés sur le compte {worker['iban']}.</p>
{PAGE_BREAK}<h2>Article 3 : durée du travail</h2><p>35 heures hebdomadaires, astreintes une semaine sur six.</p>
<p>Fait à Lyon, le 1er février 2019, en deux exemplaires.</p><p>Signatures : H. Marchetti &nbsp;&nbsp;&nbsp; T. Ngoma</p>""", work, 0.8)
    scan("s3", "scans/attestation-employeur-carvalho.jpg", "Attestation employeur", f"""
<h1>Attestation employeur</h1><p>Je soussigné Hugo Marchetti, directeur administratif de {COMPANY}, atteste que
Inès Carvalho est employée en CDI depuis le 1er septembre 2018 en qualité d'assistante de direction.</p>
<p>Attestation délivrée pour faire valoir ce que de droit, à la demande de l'intéressée (dossier de crédit immobilier).</p>
<p>Lyon, le 3 octobre 2026.</p>""", work, -0.6)
    scan("smb", "legal/contracts/accord-confidentialite-signe.pdf", "Accord de confidentialité", f"""
<h1>Accord de confidentialité</h1><p>Entre {COMPANY} et InfoGérance Alpes SAS, SIRET {siret('79120543', '0012')}.</p>
<p>Les parties s'engagent à ne divulguer aucune information relative aux salariés, aux patients des clients ou aux
procédés de l'autre partie, pendant cinq ans après la fin du contrat.</p><p>Signé à Grenoble le 12 mars 2026.</p>""", work, 1.1)
    scan("smb", "medical/certificat-aptitude-traore.png", "Avis d'aptitude", """
<h1>Avis d'aptitude médicale</h1><p>Service de santé au travail interentreprises du Rhône.</p>
<p>Salarié : Mamadou Traoré. Poste : agent logistique. Avis : apte avec réserves.</p>
<p>Réserves : pas de travail de nuit isolé ; accès à une collation à tout moment.</p><p>Dr Claire Fontaine, le 6 octobre 2026.</p>""", work, 0.4)


def smb_files(work):
    write("smb", "legal/contracts/supplier.txt", "Service agreement between Example Corp and its supplier.\nTerm: two years, renewable.\n")
    office("smb", "legal/contracts/modele-contrat-de-travail.docx", "Modèle de contrat", """
<h1>Modèle de contrat de travail (CDI)</h1><p>Entre [SOCIÉTÉ], SIRET [SIRET], et [NOM PRÉNOM], né le [DATE], numéro de
sécurité sociale [NIR].</p><h2>Période d'essai</h2><p>Deux mois, renouvelable une fois.</p>
<h2>Clause de confidentialité</h2><p>Le salarié s'interdit de divulguer les données personnelles auxquelles il accède.</p>""", work)
    office("smb", "legal/contracts/avenant-teletravail-lefebvre-ruiz.odt", "Avenant télétravail", f"""
<h1>Avenant au contrat de travail : télétravail</h1><p>Salariée : Margaux Lefebvre-Ruiz, {person(2)['email']}.</p>
<p>Deux jours de télétravail par semaine (lundi et jeudi), depuis son domicile, 27 rue Paul Bert, 69003 Lyon.</p>
<p>Motif complémentaire : aménagement recommandé par le médecin du travail à la suite d'une opération du genou.</p>""", work)
    write("smb", "procedures/procedure-sauvegarde.md",
          "# Procédure de sauvegarde des serveurs\n\n## Fréquence\n\n- Sauvegarde complète le dimanche à 2 h.\n- Incrémentale chaque nuit.\n\n"
          "## Vérification\n\n1. Contrôler le rapport du lundi.\n2. Restaurer un fichier au hasard chaque mois.\n3. Consigner le test dans le registre.\n\n"
          "## Contacts\n\nAstreinte : Thibault Ngoma, 06 39 98 13 49, support-astreinte@example.com.\n")
    office("smb", "procedures/procedure-incident-securite.docx", "Procédure incident de sécurité", """
<h1>Procédure de gestion d'un incident de sécurité</h1>
<h2>1. Détection</h2><p>Tout salarié signale un incident à securite@example.com ou au 01 99 00 66 66.</p>
<h2>2. Qualification</h2><p>Le responsable sécurité évalue l'impact sur les données personnelles.</p>
<h2>3. Notification</h2><p>En cas de violation de données, notification à la CNIL sous 72 heures et information des personnes
concernées si le risque est élevé.</p><h2>4. Retour d'expérience</h2><p>Compte rendu sous quinze jours.</p>""", work)
    office("smb", "procedures/procedure-accueil-informatique.odt", "Accueil informatique", """
<h1>Procédure d'accueil informatique d'un nouvel arrivant</h1>
<ol><li>Créer le compte la veille de l'arrivée.</li><li>Remettre le poste chiffré et la clé de sécurité.</li>
<li>Faire signer la charte informatique.</li><li>Planifier la sensibilisation au hameçonnage sous un mois.</li></ol>""", work)
    write("smb", "procedures/Procédure d'accueil – été 2026.md",
          "# Accueil des saisonniers, été 2026\n\nLes saisonniers sont accueillis le lundi à 9 h par Inès Carvalho.\n"
          "Prévoir badge, tenue et formation incendie.\n")
    office("smb", "procedures/protocoles/protocole-hygiene-des-mains.pdf", "Protocole hygiène des mains", f"""
<h1>{CLINIC} : protocole d'hygiène des mains</h1><p class="small">Référence PRO-HYG-004, version 3, validée par le CLIN.</p>
<h2>1. Objet</h2><p>Réduire les infections associées aux soins par une hygiène des mains systématique.</p>
<h2>2. Les cinq moments</h2><ol><li>Avant le contact patient.</li><li>Avant le geste aseptique.</li>
<li>Après le risque d'exposition à un liquide biologique.</li><li>Après le contact patient.</li>
<li>Après le contact avec l'environnement du patient.</li></ol>
{PAGE_BREAK}<h2>3. Technique de friction hydro-alcoolique</h2><p>Trente secondes, sur mains sèches et visiblement propres,
sans bijoux ni vernis.</p><h2>4. Indicateurs</h2>{table([["Indicateur", "Cible 2026"], ["Consommation SHA (L/1000 j)", "≥ 30"],
    ["Audits conformes", "≥ 90 %"]])}
{PAGE_BREAK}<h2>5. Traçabilité</h2><p>Audit trimestriel par l'infirmière coordinatrice, Léa Vasseur ({person(6)['email']}).</p>""", work)
    office("smb", "procedures/protocoles/protocole-gestion-des-dechets.odt", "Protocole déchets", f"""
<h1>{CLINIC} : gestion des déchets d'activités de soins</h1>
<h2>Tri</h2><ul><li>DASRI : conteneurs jaunes, piquants et tranchants en collecteurs rigides.</li>
<li>Déchets assimilés aux ordures ménagères : sacs noirs.</li></ul>
<h2>Stockage</h2><p>Local dédié, ventilé, fermé à clé ; enlèvement sous 72 heures.</p>
<h2>Responsable</h2><p>Mamadou Traoré, agent logistique, poste 4412.</p>""", work)
    office("smb", "procedures/protocoles/consignes-incendie.pdf", "Consignes incendie", """
<h1>Consignes en cas d'incendie</h1><ol><li>Donner l'alerte : 18 ou 112, puis le poste de sécurité au 01 99 00 18 18.</li>
<li>Évacuer par l'escalier le plus proche, ne jamais utiliser l'ascenseur.</li><li>Rejoindre le point de rassemblement du parking B.</li>
<li>Les guides-files vérifient les sanitaires et les salles de réunion.</li></ol>""", work)
    write("smb", "services/faq-service-client.txt",
          "Questions fréquentes du service client\n\nComment modifier mon adresse de facturation ?\n"
          "Depuis votre espace client, rubrique Mon compte.\n\nQui contacter en cas de litige ?\n"
          "Le service réclamations : reclamations@example.com, du lundi au vendredi.\n")
    write_csv("smb", "services/annuaire-services.csv", [["service", "responsable", "email", "telephone"]] + [
        ["Ressources humaines", "Camille Durandeau", person(0)["email"], "01 99 00 20 01"],
        ["Qualité", "Margaux Lefebvre-Ruiz", person(2)["email"], "01 99 00 20 02"],
        ["Support informatique", "Thibault Ngoma", person(3)["email"], "01 99 00 20 03"],
        ["Soins", "Léa Vasseur", person(6)["email"], "01 99 00 20 04"],
        ["Logistique", "Mamadou Traoré", person(7)["email"], "01 99 00 20 05"]])
    office("smb", "services/comptes-rendus/cr-service-qualite-2026-11.docx", "Compte rendu qualité", f"""
<h1>Compte rendu : réunion du service qualité</h1><p><b>Date :</b> 6 novembre 2026<br>
<b>Participants :</b> Margaux Lefebvre-Ruiz, Léa Vasseur, Sofia Brunet-Kaya</p>
<h2>Événements indésirables</h2>
<p>Deux événements déclarés en octobre : une erreur d'identito-vigilance (patiente née en 1948, chambre 214, bracelet
inversé avec sa voisine) et une rupture de stock de solution hydro-alcoolique au deuxième étage.</p>
<h2>Actions</h2>{table([["Action", "Pilote", "Échéance"], ["Double vérification des bracelets", "Léa Vasseur", "2026-11-30"],
    ["Seuil d'alerte de stock", "Mamadou Traoré", "2026-11-20"]])}""", work)
    write("smb", "medical/README.txt",
          "Dossiers de santé au travail.\nAccès réservé au service de santé au travail et aux ressources humaines.\n")


def main():
    for tool in ("soffice", "pdftoppm", "magick"):
        if shutil.which(tool) is None:
            sys.exit(f"{tool} is needed to generate the samples")
    for target in TARGETS.values():
        if target.exists():
            shutil.rmtree(target)
        target.mkdir(parents=True)
    with tempfile.TemporaryDirectory() as work:
        work = pathlib.Path(work)
        hr_files(work)
        finance_files(work)
        minutes_files(work)
        policies_files(work)
        scans(work)
        smb_files(work)


if __name__ == "__main__":
    main()
