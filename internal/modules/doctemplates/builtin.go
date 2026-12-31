package doctemplates

// certificateOfServiceHTML is the built-in certificate a leaver gets. It states what section 51(2) of
// the Employment Act lists: the employer and its address, the person, the start, the nature and usual
// place of the work, and the end. It says nothing about conduct or performance, which section 51(3)
// leaves to a separate reference the employer may refuse.
const certificateOfServiceHTML = `<p>Date of issue: {{date}}</p>` +
	`<p><b>To whom it may concern</b></p>` +
	`<p>We confirm that <b>{{employee_name}}</b> worked for <b>{{company_name}}</b> from {{start_date}} to {{last_day}}, as follows:</p>` +
	`<table>` +
	`<tr><td>Employee</td><td><b>{{employee_name}}</b></td></tr>` +
	`<tr><td>Staff number</td><td><b>{{staff_number}}</b></td></tr>` +
	`<tr><td>Employer</td><td><b>{{company_name}}</b></td></tr>` +
	`<tr><td>Employer's address</td><td><b>{{company_address}}</b></td></tr>` +
	`<tr><td>Nature of the work</td><td><b>{{role_title}}</b></td></tr>` +
	`<tr><td>Usual place of work</td><td><b>{{place_of_work}}</b></td></tr>` +
	`<tr><td>Employment started</td><td><b>{{start_date}}</b></td></tr>` +
	`<tr><td>Employment ended</td><td><b>{{last_day}}</b></td></tr>` +
	`</table>` +
	`<p>This certificate is given under section 51 of the Employment Act (Cap. 226) and is taken from our staff records. Anyone who wishes to confirm it is welcome to contact us at the address above.</p>`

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
