package doctemplates

// certificateOfServiceHTML is the built-in certificate a leaver gets. It holds only what the
// Employment Act asks for (s.51): the employer, the person, the dates, the work and its place. It
// says nothing about conduct; a reference is a separate letter the employer may refuse.
const certificateOfServiceHTML = `<p>Date: {{date}}</p>` +
	`<p><b>To whom it may concern</b></p>` +
	`<p>This is to certify that <b>{{employee_name}}</b> was employed by <b>{{company_name}}</b>, of {{company_address}}.</p>` +
	`<ul>` +
	`<li>Employment started on: <b>{{start_date}}</b></li>` +
	`<li>Employment ended on: <b>{{last_day}}</b></li>` +
	`<li>Nature of work: <b>{{role_title}}</b></li>` +
	`<li>Usual place of work: <b>{{place_of_work}}</b></li>` +
	`</ul>` +
	`<p>This certificate is issued under section 51 of the Employment Act.</p>`

// shareholdersAgreementHTML is the built-in shareholders' agreement. Companies customise it into
// their own charter; the platform can replace it for every company.
const shareholdersAgreementHTML = `<p>This Shareholders' Agreement is made on {{date}} between the shareholders of <b>{{company_name}}</b> (the "Company"), whose registered office is at {{company_address}}, as recorded in the Company's register of members (each a "Shareholder").</p>` +
	`<h3>1. Purpose</h3>` +
	`<p>The Shareholders agree how the Company is owned, governed and managed, how decisions are made, how profits are shared and how disputes are resolved. Where this agreement and the articles of association conflict, the Shareholders shall vote to amend the articles to match this agreement.</p>` +
	`<h3>2. Shareholding</h3>` +
	`<p>The shareholding of each Shareholder is as recorded in the register of members and the latest return filed with the Business Registration Service. No shares shall be issued, and no rights attached to shares changed, except as a reserved matter under clause 4.</p>` +
	`<h3>3. Board and Officers</h3>` +
	`<p>The business of the Company is managed by its Board of Directors. The Board appoints the senior officers, sets their mandates and delegated authority, and reviews their performance at least once every quarter. The appointment or removal of a director is filed with the Business Registration Service as the <b>Companies Act, 2015</b> requires.</p>` +
	`<h3>4. Decision Making</h3>` +
	`<p>Ordinary matters are decided by a majority of the directors. The following reserved matters need the written consent of all the Shareholders:</p>` +
	`<ul><li>issuing, transferring or buying back shares, or admitting a new shareholder;</li><li>changing the articles of association or the nature of the business;</li><li>borrowing, guarantees or capital expenditure above the limits set by the Board;</li><li>selling the business or a substantial part of its assets, or any merger or winding up;</li><li>any transaction between the Company and a Shareholder, director or their relatives.</li></ul>` +
	`<h3>5. Remuneration and Dividends</h3>` +
	`<p>Directors and officers are paid only as set out in the Company's officer pay policy and their terms of engagement. Dividends are declared only out of distributable profits after all operating expenses, liabilities and taxes, including Corporate Income Tax, and after any reserve the Board sets, and are paid in proportion to shareholding.</p>` +
	`<h3>6. Transfer of Shares</h3>` +
	`<p>A Shareholder who wishes to sell shares shall first offer them to the other Shareholders in proportion to their holdings, at a price agreed or, failing agreement, set by an independent valuer appointed by the Board. Shares may be transferred to a third party only if the other Shareholders decline the offer within thirty (30) days.</p>` +
	`<h3>7. Confidentiality and Non-Competition</h3>` +
	`<p>Each Shareholder shall keep the Company's confidential information secret and, while a Shareholder and for twelve (12) months after, shall not run or work for a business that competes directly with the Company, nor solicit its clients or staff, without the written consent of the other Shareholders.</p>` +
	`<h3>8. Deadlock and Disputes</h3>` +
	`<p>Any dispute shall be resolved as follows: (a) the party raising it gives written notice; (b) the parties negotiate in good faith for fourteen (14) days; (c) failing settlement, the dispute goes to mediation, which shall begin within thirty (30) days; and (d) if mediation fails, the dispute is finally settled by arbitration before a sole arbitrator under the <b>Arbitration Act, 1995</b>, administered under the rules of the <b>Nairobi Centre for International Arbitration</b>.</p>` +
	`<h3>9. Governing Law</h3>` +
	`<p>This agreement is governed by the laws of the <b>Republic of Kenya</b>.</p>` +
	`<p><b>IN WITNESS WHEREOF</b> the Shareholders have signed this agreement on the dates set out below.</p>`
