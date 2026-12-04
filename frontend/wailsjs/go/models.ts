export namespace app {
	
	export class StorageLocation {
	    kind: string;
	    reason: string;
	    path: string;
	
	    static createFrom(source: any = {}) {
	        return new StorageLocation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.reason = source["reason"];
	        this.path = source["path"];
	    }
	}
	export class ResumeInspection {
	    resumable: boolean;
	    root?: string;
	    output?: string;
	    rows: number;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ResumeInspection(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.resumable = source["resumable"];
	        this.root = source["root"];
	        this.output = source["output"];
	        this.rows = source["rows"];
	        this.error = source["error"];
	    }
	}
	export class PreflightResult {
	    root: string;
	    output: string;
	    resume: ResumeInspection;
	    willResume: boolean;
	    source: StorageLocation;
	    destination: StorageLocation;
	    requiresStorageConsent: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PreflightResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.root = source["root"];
	        this.output = source["output"];
	        this.resume = this.convertValues(source["resume"], ResumeInspection);
	        this.willResume = source["willResume"];
	        this.source = this.convertValues(source["source"], StorageLocation);
	        this.destination = this.convertValues(source["destination"], StorageLocation);
	        this.requiresStorageConsent = source["requiresStorageConsent"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class RunRequest {
	    root: string;
	    output: string;
	    workers: number;
	    mode: string;
	    storageApproved?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new RunRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.root = source["root"];
	        this.output = source["output"];
	        this.workers = source["workers"];
	        this.mode = source["mode"];
	        this.storageApproved = source["storageApproved"];
	    }
	}

}

